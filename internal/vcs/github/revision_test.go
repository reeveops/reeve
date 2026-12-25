package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/reeveops/reeve/internal/vcs"
)

// Fixed object IDs for the fake repository. Blob IDs are computed from
// content, because the code under test verifies them.
const (
	commitSHA   = "1111111111111111111111111111111111111111"
	rootTreeSHA = "2222222222222222222222222222222222222222"
	reeveSHA    = "3333333333333333333333333333333333333333"
	githubSHA   = "4444444444444444444444444444444444444444"
	docsSHA     = "5555555555555555555555555555555555555555"
	subdirSHA   = "6666666666666666666666666666666666666666"
	otherSHA    = "7777777777777777777777777777777777777777"
)

type fakeEntry struct {
	Path string `json:"path"`
	Mode string `json:"mode"`
	Type string `json:"type"`
	SHA  string `json:"sha"`
	Size int    `json:"size,omitempty"`
}

// fakeRepo is an in-memory git object store served over the GitHub Git data
// API. Tests mutate it to build each hostile shape.
type fakeRepo struct {
	mu sync.Mutex
	// commits maps a requested commit SHA to the SHA and tree the server
	// answers with.
	commits map[string][2]string
	trees   map[string][]fakeEntry
	// truncated marks trees the server reports as truncated.
	truncated map[string]bool
	// treeAnswers overrides the SHA the server reports for a tree.
	treeAnswers map[string]string
	blobs       map[string][]byte
	// requests records every path the server saw.
	requests []string
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		commits:     map[string][2]string{commitSHA: {commitSHA, rootTreeSHA}},
		trees:       map[string][]fakeEntry{},
		truncated:   map[string]bool{},
		treeAnswers: map[string]string{},
		blobs:       map[string][]byte{},
	}
}

// file stores content as a blob and returns a regular-file entry for it.
func (r *fakeRepo) file(name, content string) fakeEntry {
	id := gitBlobID([]byte(content), 40)
	r.blobs[id] = []byte(content)
	return fakeEntry{Path: name, Mode: modeFile, Type: "blob", SHA: id, Size: len(content)}
}

func dirEntry(name, sha string) fakeEntry {
	return fakeEntry{Path: name, Mode: modeDir, Type: "tree", SHA: sha}
}

func (r *fakeRepo) seen() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.requests...)
}

func (r *fakeRepo) client(t *testing.T) *Client {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/repos/o/r/git/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.requests = append(r.requests, req.URL.Path)
		rest := strings.TrimPrefix(req.URL.Path, "/repos/o/r/git/")
		kind, id, _ := strings.Cut(rest, "/")
		switch kind {
		case "commits":
			c, ok := r.commits[id]
			if !ok {
				http.NotFound(w, req)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": c[0], "tree": map[string]string{"sha": c[1]}})
		case "trees":
			entries, ok := r.trees[id]
			if !ok {
				http.NotFound(w, req)
				return
			}
			answer := id
			if other, ok := r.treeAnswers[id]; ok {
				answer = other
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"sha": answer, "tree": entries, "truncated": r.truncated[id]})
		case "blobs":
			data, ok := r.blobs[id]
			if !ok {
				http.NotFound(w, req)
				return
			}
			_, _ = w.Write(data)
		default:
			http.NotFound(w, req)
		}
	})
	// Any request outside the Git data API is a bug: a read by branch name
	// or through the contents API would not be pinned to the commit.
	mux.HandleFunc("/", func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, req.URL.Path)
		r.mu.Unlock()
		http.Error(w, "unexpected request", http.StatusTeapot)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return newFakeClient(t, srv)
}

const sharedYAML = "version: 1\nconfig_type: shared\n"
const engineYAML = "version: 1\nconfig_type: engine\n"

// standardRepo holds a valid .reeve directory and all three CODEOWNERS
// locations.
func standardRepo() *fakeRepo {
	r := newFakeRepo()
	r.trees[rootTreeSHA] = []fakeEntry{
		dirEntry(".reeve", reeveSHA),
		dirEntry(".github", githubSHA),
		dirEntry("docs", docsSHA),
		r.file("CODEOWNERS", "* @root\n"),
		r.file("README.md", "readme"),
	}
	r.trees[reeveSHA] = []fakeEntry{
		r.file("shared.yaml", sharedYAML),
		r.file("pulumi.yml", engineYAML),
		r.file("notes.txt", "ignored"),
		dirEntry("policies", subdirSHA),
	}
	r.trees[githubSHA] = []fakeEntry{r.file("CODEOWNERS", "* @github\n")}
	r.trees[docsSHA] = []fakeEntry{r.file("CODEOWNERS", "* @docs\n")}
	return r
}

func TestReadConfigAt(t *testing.T) {
	t.Parallel()
	r := standardRepo()
	files, err := r.client(t).ReadConfigAt(context.Background(), "o/r", commitSHA)
	if err != nil {
		t.Fatal(err)
	}
	want := []vcs.RevisionFile{
		{Path: ".reeve/pulumi.yml", Data: []byte(engineYAML)},
		{Path: ".reeve/shared.yaml", Data: []byte(sharedYAML)},
	}
	if len(files) != len(want) {
		t.Fatalf("got %d files, want %d: %+v", len(files), len(want), files)
	}
	for i := range want {
		if files[i].Path != want[i].Path || string(files[i].Data) != string(want[i].Data) {
			t.Errorf("file %d = %q %q, want %q %q", i, files[i].Path, files[i].Data, want[i].Path, want[i].Data)
		}
	}
	// Every request names an object by ID. Nothing resolves a branch.
	for _, p := range r.seen() {
		if !strings.HasPrefix(p, "/repos/o/r/git/") {
			t.Errorf("request outside the Git data API: %s", p)
		}
	}
}

// An executable regular file (mode 100755) is still a regular file.
func TestReadConfigAtAcceptsExecutableFile(t *testing.T) {
	t.Parallel()
	r := standardRepo()
	exe := r.file("shared.yaml", sharedYAML)
	exe.Mode = modeExecutable
	r.trees[reeveSHA] = []fakeEntry{exe}
	files, err := r.client(t).ReadConfigAt(context.Background(), "o/r", commitSHA)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Path != ".reeve/shared.yaml" || string(files[0].Data) != sharedYAML {
		t.Fatalf("got %+v", files)
	}
}

func TestReadConfigAtRepositoryNameIsCaseInsensitive(t *testing.T) {
	t.Parallel()
	if _, err := standardRepo().client(t).ReadConfigAt(context.Background(), "O/R", commitSHA); err != nil {
		t.Fatal(err)
	}
}

func TestReadConfigAtSHA256Repository(t *testing.T) {
	t.Parallel()
	const (
		commit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		root   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		reeve  = "cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc"
	)
	r := newFakeRepo()
	r.commits[commit] = [2]string{commit, root}
	id := gitBlobID([]byte(sharedYAML), 64)
	r.blobs[id] = []byte(sharedYAML)
	r.trees[root] = []fakeEntry{dirEntry(".reeve", reeve)}
	r.trees[reeve] = []fakeEntry{{Path: "shared.yaml", Mode: modeFile, Type: "blob", SHA: id, Size: len(sharedYAML)}}
	files, err := r.client(t).ReadConfigAt(context.Background(), "o/r", commit)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || string(files[0].Data) != sharedYAML {
		t.Fatalf("got %+v", files)
	}
}

func TestReadConfigAtFailsClosed(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", vcs.MaxRevisionFileBytes+1)
	cases := []struct {
		name string
		repo string
		sha  string
		// mutate turns the standard repository into the hostile shape.
		mutate func(r *fakeRepo)
		want   error
		// noRequests asserts the refusal happened before any API call.
		noRequests bool
		// noBlobs asserts no file content was fetched.
		noBlobs bool
	}{
		{name: "fork repository", repo: "attacker/r", want: vcs.ErrWrongRepository, noRequests: true},
		{name: "branch name", sha: "main", want: vcs.ErrNotExactRevision, noRequests: true},
		{name: "short SHA", sha: commitSHA[:7], want: vcs.ErrNotExactRevision, noRequests: true},
		{name: "uppercase SHA", sha: strings.ToUpper("abcdefabcdefabcdefabcdefabcdefabcdefabcd"), want: vcs.ErrNotExactRevision, noRequests: true},
		{name: "empty SHA", sha: "-", want: vcs.ErrNotExactRevision, noRequests: true},
		{
			name:   "unknown commit",
			sha:    otherSHA,
			want:   vcs.ErrRevisionNotFound,
			mutate: func(*fakeRepo) {},
		},
		{
			name:   "server answers for another commit",
			mutate: func(r *fakeRepo) { r.commits[commitSHA] = [2]string{otherSHA, rootTreeSHA} },
			want:   vcs.ErrRevisionMismatch,
		},
		{
			name:   "commit names no tree",
			mutate: func(r *fakeRepo) { r.commits[commitSHA] = [2]string{commitSHA, ""} },
			want:   vcs.ErrRevisionMismatch,
		},
		{
			name:   "no .reeve directory",
			mutate: func(r *fakeRepo) { r.trees[rootTreeSHA] = []fakeEntry{r.file("README.md", "readme")} },
			want:   vcs.ErrRevisionFileNotFound,
		},
		{
			name: ".reeve is a symlink",
			mutate: func(r *fakeRepo) {
				link := r.file(".reeve", "../elsewhere")
				link.Mode = "120000"
				r.trees[rootTreeSHA] = []fakeEntry{link}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: ".reeve is a submodule",
			mutate: func(r *fakeRepo) {
				r.trees[rootTreeSHA] = []fakeEntry{{Path: ".reeve", Mode: "160000", Type: "commit", SHA: otherSHA}}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: ".reeve is a regular file",
			mutate: func(r *fakeRepo) {
				r.trees[rootTreeSHA] = []fakeEntry{r.file(".reeve", "not a directory")}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: "config file is a symlink",
			mutate: func(r *fakeRepo) {
				link := r.file("shared.yaml", "/etc/passwd")
				link.Mode = "120000"
				r.trees[reeveSHA] = []fakeEntry{link}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: "config file is a submodule",
			mutate: func(r *fakeRepo) {
				r.trees[reeveSHA] = []fakeEntry{{Path: "shared.yaml", Mode: "160000", Type: "commit", SHA: otherSHA}}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: "config file is a directory",
			mutate: func(r *fakeRepo) {
				r.trees[reeveSHA] = []fakeEntry{dirEntry("shared.yaml", subdirSHA)}
			},
			want: vcs.ErrNotRegularFile, noBlobs: true,
		},
		{
			name: "declared size over the cap",
			mutate: func(r *fakeRepo) {
				e := r.file("shared.yaml", sharedYAML)
				e.Size = vcs.MaxRevisionFileBytes + 1
				r.trees[reeveSHA] = []fakeEntry{e}
			},
			want: vcs.ErrRevisionFileTooLarge, noBlobs: true,
		},
		{
			name: "body larger than the declared size",
			mutate: func(r *fakeRepo) {
				e := r.file("shared.yaml", big)
				e.Size = 10
				r.trees[reeveSHA] = []fakeEntry{e}
			},
			want: vcs.ErrRevisionFileTooLarge,
		},
		{
			name: "content does not match its object ID",
			mutate: func(r *fakeRepo) {
				e := r.file("shared.yaml", sharedYAML)
				r.blobs[e.SHA] = []byte("version: 1\nconfig_type: shared\napprovals: {}\n")
				r.trees[reeveSHA] = []fakeEntry{e}
			},
			want: vcs.ErrRevisionMismatch,
		},
		{
			name: "blob ID is not a full SHA",
			mutate: func(r *fakeRepo) {
				r.trees[reeveSHA] = []fakeEntry{{Path: "shared.yaml", Mode: modeFile, Type: "blob", SHA: "abc"}}
			},
			want: vcs.ErrRevisionMismatch, noBlobs: true,
		},
		{
			name:   "server answers for another root tree",
			mutate: func(r *fakeRepo) { r.treeAnswers[rootTreeSHA] = otherSHA },
			want:   vcs.ErrRevisionMismatch, noBlobs: true,
		},
		{
			name:   "server answers for another .reeve tree",
			mutate: func(r *fakeRepo) { r.treeAnswers[reeveSHA] = otherSHA },
			want:   vcs.ErrRevisionMismatch, noBlobs: true,
		},
		{
			name: "config file listed twice",
			mutate: func(r *fakeRepo) {
				r.trees[reeveSHA] = []fakeEntry{r.file("shared.yaml", sharedYAML), r.file("shared.yaml", engineYAML)}
			},
			want: vcs.ErrRevisionMismatch, noBlobs: true,
		},
		{
			name: "config file name holds a path separator",
			mutate: func(r *fakeRepo) {
				r.trees[reeveSHA] = []fakeEntry{r.file("../shared.yaml", sharedYAML)}
			},
			want: vcs.ErrRevisionMismatch, noBlobs: true,
		},
		{
			name:   "root listing truncated",
			mutate: func(r *fakeRepo) { r.truncated[rootTreeSHA] = true },
			want:   vcs.ErrIncompleteListing, noBlobs: true,
		},
		{
			name:   ".reeve listing truncated",
			mutate: func(r *fakeRepo) { r.truncated[reeveSHA] = true },
			want:   vcs.ErrIncompleteListing, noBlobs: true,
		},
		{
			name: "too many config files",
			mutate: func(r *fakeRepo) {
				var entries []fakeEntry
				for i := 0; i <= maxConfigFiles; i++ {
					entries = append(entries, r.file(fmt.Sprintf("f%d.yaml", i), sharedYAML))
				}
				r.trees[reeveSHA] = entries
			},
			want: vcs.ErrRevisionFileTooLarge, noBlobs: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := standardRepo()
			if tc.mutate != nil {
				tc.mutate(r)
			}
			repo, sha := tc.repo, tc.sha
			if repo == "" {
				repo = "o/r"
			}
			switch sha {
			case "":
				sha = commitSHA
			case "-":
				sha = ""
			}
			files, err := r.client(t).ReadConfigAt(context.Background(), repo, sha)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if files != nil {
				t.Errorf("a refused read returned files: %+v", files)
			}
			seen := r.seen()
			if tc.noRequests && len(seen) != 0 {
				t.Errorf("refusal made requests: %v", seen)
			}
			if tc.noBlobs {
				for _, p := range seen {
					if strings.Contains(p, "/git/blobs/") {
						t.Errorf("refusal fetched content: %s", p)
					}
				}
			}
		})
	}
}

// A commit the server does not have is not "the file is absent": no tree was
// read, so a caller must not treat the path as proven missing.
func TestUnknownCommitIsNotFileNotFound(t *testing.T) {
	t.Parallel()
	r := standardRepo()
	_, err := r.client(t).ReadConfigAt(context.Background(), "o/r", otherSHA)
	if errors.Is(err, vcs.ErrRevisionFileNotFound) {
		t.Errorf("ReadConfigAt reported an unknown commit as a missing file: %v", err)
	}
	_, err = r.client(t).ReadCodeownersAt(context.Background(), "o/r", otherSHA, "CODEOWNERS")
	if errors.Is(err, vcs.ErrRevisionFileNotFound) {
		t.Errorf("ReadCodeownersAt reported an unknown commit as a missing file: %v", err)
	}
}

// Inputs exactly at a limit are accepted. The over-limit cases live in the
// FailsClosed tables.
func TestReadAtLimitsAreInclusive(t *testing.T) {
	t.Parallel()
	atCap := strings.Repeat("x", vcs.MaxRevisionFileBytes)

	t.Run("config file of exactly the size cap", func(t *testing.T) {
		t.Parallel()
		r := standardRepo()
		r.trees[reeveSHA] = []fakeEntry{r.file("shared.yaml", atCap)}
		files, err := r.client(t).ReadConfigAt(context.Background(), "o/r", commitSHA)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != 1 || len(files[0].Data) != vcs.MaxRevisionFileBytes {
			t.Fatalf("got %d files, want one of %d bytes", len(files), vcs.MaxRevisionFileBytes)
		}
	})

	t.Run("exactly the maximum number of config files", func(t *testing.T) {
		t.Parallel()
		r := standardRepo()
		var entries []fakeEntry
		for i := 0; i < maxConfigFiles; i++ {
			entries = append(entries, r.file(fmt.Sprintf("f%d.yaml", i), sharedYAML))
		}
		r.trees[reeveSHA] = entries
		files, err := r.client(t).ReadConfigAt(context.Background(), "o/r", commitSHA)
		if err != nil {
			t.Fatal(err)
		}
		if len(files) != maxConfigFiles {
			t.Fatalf("got %d files, want %d", len(files), maxConfigFiles)
		}
	})

	t.Run("CODEOWNERS of exactly the size cap", func(t *testing.T) {
		t.Parallel()
		r := standardRepo()
		r.trees[rootTreeSHA] = []fakeEntry{r.file("CODEOWNERS", atCap)}
		got, err := r.client(t).ReadCodeownersAt(context.Background(), "o/r", commitSHA, "CODEOWNERS")
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != vcs.MaxRevisionFileBytes {
			t.Fatalf("got %d bytes, want %d", len(got), vcs.MaxRevisionFileBytes)
		}
	})
}

func TestReadConfigAtTransportFailure(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	files, err := newFakeClient(t, srv).ReadConfigAt(context.Background(), "o/r", commitSHA)
	if err == nil || files != nil {
		t.Fatalf("files = %+v, err = %v; want an error and no files", files, err)
	}
	// A server failure is not "the file is absent".
	if errors.Is(err, vcs.ErrRevisionFileNotFound) {
		t.Errorf("a 500 was reported as not found: %v", err)
	}
}

func TestReadCodeownersAt(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]string{
		"CODEOWNERS":         "* @root\n",
		".github/CODEOWNERS": "* @github\n",
		"docs/CODEOWNERS":    "* @docs\n",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := standardRepo()
			got, err := r.client(t).ReadCodeownersAt(context.Background(), "o/r", commitSHA, path)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != want {
				t.Errorf("got %q, want %q", got, want)
			}
			for _, p := range r.seen() {
				if !strings.HasPrefix(p, "/repos/o/r/git/") {
					t.Errorf("request outside the Git data API: %s", p)
				}
			}
		})
	}
}

func TestReadCodeownersAtAllowlist(t *testing.T) {
	t.Parallel()
	for _, path := range []string{
		"",
		"/CODEOWNERS",
		"./CODEOWNERS",
		"codeowners",
		"CODEOWNERS/",
		".github/../CODEOWNERS",
		".github//CODEOWNERS",
		"docs/CODEOWNERS ",
		".gitlab/CODEOWNERS",
		".reeve/shared.yaml",
		"README.md",
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := standardRepo()
			got, err := r.client(t).ReadCodeownersAt(context.Background(), "o/r", commitSHA, path)
			if !errors.Is(err, vcs.ErrPathNotAllowed) {
				t.Fatalf("err = %v, want %v", err, vcs.ErrPathNotAllowed)
			}
			if got != nil {
				t.Errorf("a refused read returned content: %q", got)
			}
			if seen := r.seen(); len(seen) != 0 {
				t.Errorf("refusal made requests: %v", seen)
			}
		})
	}
}

func TestReadCodeownersAtFailsClosed(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		repo   string
		sha    string
		path   string
		mutate func(r *fakeRepo)
		want   error
	}{
		{name: "fork repository", repo: "attacker/r", path: "CODEOWNERS", want: vcs.ErrWrongRepository},
		{name: "branch name", sha: "main", path: "CODEOWNERS", want: vcs.ErrNotExactRevision},
		{name: "unknown commit", sha: otherSHA, path: "CODEOWNERS", want: vcs.ErrRevisionNotFound},
		{
			name: "file missing", path: ".github/CODEOWNERS",
			mutate: func(r *fakeRepo) { r.trees[githubSHA] = nil },
			want:   vcs.ErrRevisionFileNotFound,
		},
		{
			name: "directory missing", path: "docs/CODEOWNERS",
			mutate: func(r *fakeRepo) { r.trees[rootTreeSHA] = []fakeEntry{r.file("README.md", "readme")} },
			want:   vcs.ErrRevisionFileNotFound,
		},
		{
			name: "directory is a symlink", path: ".github/CODEOWNERS",
			mutate: func(r *fakeRepo) {
				link := r.file(".github", "docs")
				link.Mode = "120000"
				r.trees[rootTreeSHA] = []fakeEntry{link}
			},
			want: vcs.ErrNotRegularFile,
		},
		{
			name: "file is a symlink", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) {
				link := r.file("CODEOWNERS", "docs/CODEOWNERS")
				link.Mode = "120000"
				r.trees[rootTreeSHA] = []fakeEntry{link}
			},
			want: vcs.ErrNotRegularFile,
		},
		{
			name: "file is a submodule", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) {
				r.trees[rootTreeSHA] = []fakeEntry{{Path: "CODEOWNERS", Mode: "160000", Type: "commit", SHA: otherSHA}}
			},
			want: vcs.ErrNotRegularFile,
		},
		{
			name: "file is a directory", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) { r.trees[rootTreeSHA] = []fakeEntry{dirEntry("CODEOWNERS", subdirSHA)} },
			want:   vcs.ErrNotRegularFile,
		},
		{
			name: "oversized", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) {
				e := r.file("CODEOWNERS", "* @root\n")
				e.Size = vcs.MaxRevisionFileBytes + 1
				r.trees[rootTreeSHA] = []fakeEntry{e}
			},
			want: vcs.ErrRevisionFileTooLarge,
		},
		{
			name: "content does not match its object ID", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) {
				e := r.file("CODEOWNERS", "* @root\n")
				r.blobs[e.SHA] = []byte("* @attacker\n")
				r.trees[rootTreeSHA] = []fakeEntry{e}
			},
			want: vcs.ErrRevisionMismatch,
		},
		{
			name: "server answers for another commit", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) { r.commits[commitSHA] = [2]string{otherSHA, rootTreeSHA} },
			want:   vcs.ErrRevisionMismatch,
		},
		{
			name: "listing truncated", path: "CODEOWNERS",
			mutate: func(r *fakeRepo) { r.truncated[rootTreeSHA] = true },
			want:   vcs.ErrIncompleteListing,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := standardRepo()
			if tc.mutate != nil {
				tc.mutate(r)
			}
			repo, sha := tc.repo, tc.sha
			if repo == "" {
				repo = "o/r"
			}
			if sha == "" {
				sha = commitSHA
			}
			got, err := r.client(t).ReadCodeownersAt(context.Background(), repo, sha, tc.path)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if got != nil {
				t.Errorf("a refused read returned content: %q", got)
			}
		})
	}
}

// A missing file in one allowlisted location never reads another location.
func TestReadCodeownersAtDoesNotFallBack(t *testing.T) {
	t.Parallel()
	r := standardRepo()
	r.trees[githubSHA] = nil
	_, err := r.client(t).ReadCodeownersAt(context.Background(), "o/r", commitSHA, ".github/CODEOWNERS")
	if !errors.Is(err, vcs.ErrRevisionFileNotFound) {
		t.Fatalf("err = %v, want %v", err, vcs.ErrRevisionFileNotFound)
	}
	for _, p := range r.seen() {
		if strings.Contains(p, "/git/blobs/") {
			t.Errorf("read content from another location: %s", p)
		}
	}
}

func TestGetPRSnapshot(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// headRepo is the head repository's full name. Empty makes the
		// server send "repo": null, as GitHub does for a deleted fork.
		headRepo string
		wantFork bool
	}{
		{name: "same repository", headRepo: "o/r"},
		{name: "fork", headRepo: "attacker/r", wantFork: true},
		{name: "head repository omitted", wantFork: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mux := http.NewServeMux()
			mux.HandleFunc("/repos/o/r/pulls/7", func(w http.ResponseWriter, _ *http.Request) {
				headRepo := "null"
				if tc.headRepo != "" {
					headRepo = fmt.Sprintf(`{"full_name": %q}`, tc.headRepo)
				}
				fmt.Fprintf(w, `{
					"number": 7,
					"head": {"sha": %q, "ref": "feature", "repo": %s},
					"base": {"sha": %q, "ref": "main", "repo": {"full_name": "o/r"}}
				}`, otherSHA, headRepo, commitSHA)
			})
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			pr, err := newFakeClient(t, srv).GetPR(context.Background(), 7)
			if err != nil {
				t.Fatal(err)
			}
			if pr.HeadSHA != otherSHA || pr.BaseSHA != commitSHA {
				t.Errorf("HeadSHA = %q, BaseSHA = %q", pr.HeadSHA, pr.BaseSHA)
			}
			if pr.BaseRepo != "o/r" || pr.HeadRepo != tc.headRepo {
				t.Errorf("BaseRepo = %q, HeadRepo = %q", pr.BaseRepo, pr.HeadRepo)
			}
			if pr.IsFork != tc.wantFork {
				t.Errorf("IsFork = %v, want %v", pr.IsFork, tc.wantFork)
			}
			if pr.BaseRef != "main" {
				t.Errorf("BaseRef = %q", pr.BaseRef)
			}
		})
	}
}

func TestGetPRAPIFailure(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	pr, err := newFakeClient(t, srv).GetPR(context.Background(), 7)
	if err == nil {
		t.Fatal("want an error")
	}
	if pr != nil {
		t.Errorf("a failed lookup returned a PR: %+v", pr)
	}
}
