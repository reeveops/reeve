package main

import (
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/core/breakglass"
	"github.com/reeveops/reeve/internal/run"
)

func TestJustificationFlags(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		args       []string
		wantErr    string
		wantMin    *int
		wantBanned []string
		bannedNil  bool
	}{
		{name: "unpassed flags leave config in charge", bannedNil: true},
		{name: "min length passed", args: []string{"--justification-min-length", "12"}, wantMin: intp(12), bannedNil: true},
		{name: "min length 0 passed", args: []string{"--justification-min-length", "0"}, wantMin: intp(0), bannedNil: true},
		{name: "negative min length rejected", args: []string{"--justification-min-length", "-3"}, wantErr: "must be 0"},
		{name: "banned default expands", args: []string{"--justification-banned", "default"}, wantBanned: breakglass.DefaultBanned},
		{name: "banned list", args: []string{"--justification-banned", "because,see ticket"}, wantBanned: []string{"because", "see ticket"}},
		{name: "banned empty clears config list", args: []string{"--justification-banned", ""}, wantBanned: []string{}},
		{name: "default mixed with phrases rejected", args: []string{"--justification-banned", "default,fix"}, wantErr: "must be the only value"},
		{name: "punctuation-only phrase rejected", args: []string{"--justification-banned", "..."}, wantErr: "empty after removing punctuation"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := newApplyCmd()
			if err := cmd.ParseFlags(tc.args); err != nil {
				t.Fatal(err)
			}
			req := &run.BreakGlassRequest{Justification: "prod is down"}
			err := applyJustificationFlags(cmd, req)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want error containing %q, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (tc.wantMin == nil) != (req.MinLength == nil) || (tc.wantMin != nil && *tc.wantMin != *req.MinLength) {
				t.Fatalf("MinLength = %v, want %v", req.MinLength, tc.wantMin)
			}
			if tc.bannedNil {
				if req.Banned != nil {
					t.Fatalf("Banned must stay nil, got %#v", req.Banned)
				}
				return
			}
			if req.Banned == nil || strings.Join(req.Banned, "|") != strings.Join(tc.wantBanned, "|") {
				t.Fatalf("Banned = %#v, want %#v", req.Banned, tc.wantBanned)
			}
		})
	}
}

func intp(n int) *int { return &n }
