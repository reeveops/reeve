package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/config/schemas"
)

// TestEveryGitHubClientGetsCommentAuthorOptions: every command that builds a
// GitHub client passes the comment author options. A construction site that
// drops them would ignore --comment-author and comments.author.
func TestEveryGitHubClientGetsCommentAuthorOptions(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	call := regexp.MustCompile(`gh\.New\([^\n]*\)`)
	sites := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllString(string(data), -1) {
			sites++
			if !strings.Contains(m, "commentAuthorOptions(") {
				t.Errorf("%s: %s does not pass commentAuthorOptions", f, m)
			}
		}
	}
	if sites == 0 {
		t.Fatal("no gh.New call found; the pattern is stale")
	}
}

// TestCommentAuthorOptionsReachTheClient builds the real client through
// newGitHubClient against a fake API and checks which comment it edits.
func TestCommentAuthorOptionsReachTheClient(t *testing.T) {
	cases := []struct {
		name       string
		flag       string
		configEdit bool
		wantEdit   string // login whose marker comment is edited; "" = new comment
	}{
		{name: "config author on a PR without config edits", wantEdit: "cfg-author[bot]"},
		{name: "config author ignored on a PR that edits config", configEdit: true},
		{name: "flag wins over config", flag: "flag-author[bot]", configEdit: true, wantEdit: "flag-author[bot]"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			edited, created := "", false
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/org/repo/pulls/12/files", func(w http.ResponseWriter, _ *http.Request) {
				if tc.configEdit {
					fmt.Fprint(w, `[{"filename":".reeve/shared.yaml"}]`)
					return
				}
				fmt.Fprint(w, `[{"filename":"stacks/app/main.tf"}]`)
			})
			mux.HandleFunc("/repos/org/repo/issues/12/comments", func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost {
					created = true
					fmt.Fprint(w, `{"id":9,"user":{"login":"github-actions[bot]"},"body":"new"}`)
					return
				}
				fmt.Fprint(w, `[{"id":1,"user":{"login":"cfg-author[bot]"},"body":"<!-- m -->"},{"id":2,"user":{"login":"flag-author[bot]"},"body":"<!-- m -->"}]`)
			})
			for id, login := range map[int]string{1: "cfg-author[bot]", 2: "flag-author[bot]"} {
				login := login
				mux.HandleFunc(fmt.Sprintf("/repos/org/repo/issues/comments/%d", id), func(w http.ResponseWriter, _ *http.Request) {
					edited = login
					fmt.Fprintf(w, `{"id":1,"user":{"login":%q},"body":"x"}`, login)
				})
			}
			// GITHUB_API_URL selects the enterprise client, which adds /api/v3.
			srv := httptest.NewServer(http.StripPrefix("/api/v3", mux))
			defer srv.Close()
			t.Setenv("GITHUB_API_URL", srv.URL)
			t.Setenv("REEVE_TOKEN_IS_DEFAULT", "true")

			args := []string{}
			if tc.flag != "" {
				args = append(args, "--comment-author", tc.flag)
			}
			cmd, err := flagCmd(args...)
			if err != nil {
				t.Fatal(err)
			}
			shared := &schemas.Shared{Comments: schemas.CommentsConfig{Author: "cfg-author[bot]"}}
			client, err := newGitHubClient(context.Background(), cmd, "test-token", "org/repo", shared)
			if err != nil {
				t.Fatal(err)
			}
			if err := client.UpsertComment(context.Background(), 12, "<!-- m --> body", "<!-- m -->"); err != nil {
				t.Fatal(err)
			}
			if edited != tc.wantEdit || created != (tc.wantEdit == "") {
				t.Fatalf("edited=%q created=%v, want edited=%q", edited, created, tc.wantEdit)
			}
		})
	}
}
