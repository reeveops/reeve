package github

import (
	"bytes"
	"context"
	"crypto/sha1" // #nosec G505 -- git object IDs are SHA-1; this checks content against the ID git assigned, it is not a security hash of our choosing
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"sort"
	"strings"

	gh "github.com/google/go-github/v66/github"

	"github.com/reeveops/reeve/internal/vcs"
)

// Git tree entry modes. A trusted read accepts regular files only.
const (
	modeFile       = "100644"
	modeExecutable = "100755"
	modeDir        = "040000"
)

// configDir is the only directory ReadConfigAt reads.
const configDir = ".reeve"

// maxConfigFiles bounds how many config files one revision can hold. The
// loader accepts one file per config type, so a real directory is far
// below this.
const maxConfigFiles = 64

// codeownersPaths is the full set ReadCodeownersAt can read: the three
// locations GitHub recognizes.
var codeownersPaths = map[string]bool{
	"CODEOWNERS":         true,
	".github/CODEOWNERS": true,
	"docs/CODEOWNERS":    true,
}

// ReadConfigAt returns every `.reeve/*.yaml` and `.reeve/*.yml` file of repo
// at the exact commit sha, sorted by path.
//
// It is the read behind trusted configuration, so every doubt fails closed:
//
//   - sha must be a full commit SHA, and the server must answer for that
//     commit (vcs.ErrNotExactRevision, vcs.ErrRevisionMismatch).
//   - repo must be the repository this client is bound to
//     (vcs.ErrWrongRepository). A fork PR cannot route the read to the fork.
//   - `.reeve` must be a real directory, and each config file a regular
//     file. A symlink, a submodule or a directory in their place is never
//     followed (vcs.ErrNotRegularFile).
//   - A file over vcs.MaxRevisionFileBytes is refused
//     (vcs.ErrRevisionFileTooLarge).
//   - File content must hash to the object ID the commit's tree names
//     (vcs.ErrRevisionMismatch).
//   - A commit the server does not have is vcs.ErrRevisionNotFound.
//   - A missing `.reeve` directory in a commit that was read is
//     vcs.ErrRevisionFileNotFound. There is no fallback to another revision.
//
// Entries of `.reeve` that are not YAML files are ignored, as the on-disk
// loader ignores them. Nothing outside `.reeve` is read.
func (c *Client) ReadConfigAt(ctx context.Context, repo, sha string) ([]vcs.RevisionFile, error) {
	root, err := c.revisionTree(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	dir, err := c.subtree(ctx, root, configDir)
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", configDir, sha, err)
	}
	var names []string
	entries := map[string]*gh.TreeEntry{}
	for _, e := range dir {
		name := e.GetPath()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue
		}
		// A git tree lists each direct child once, by a name with no
		// slash. A listing that breaks either rule is not that tree: a
		// slash yields a path outside .reeve, and a repeat yields two
		// files with one path.
		if strings.Contains(name, "/") {
			return nil, fmt.Errorf("%s at %s lists entry %q with a path separator: %w",
				configDir, sha, name, vcs.ErrRevisionMismatch)
		}
		if _, dup := entries[name]; dup {
			return nil, fmt.Errorf("%s at %s lists %q more than once: %w",
				configDir, sha, name, vcs.ErrRevisionMismatch)
		}
		names = append(names, name)
		entries[name] = e
	}
	if len(names) > maxConfigFiles {
		return nil, fmt.Errorf("%s at %s holds %d config files (max %d): %w",
			configDir, sha, len(names), maxConfigFiles, vcs.ErrRevisionFileTooLarge)
	}
	sort.Strings(names)
	out := make([]vcs.RevisionFile, 0, len(names))
	for _, name := range names {
		path := configDir + "/" + name
		data, err := c.regularFile(ctx, entries[name])
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", path, sha, err)
		}
		out = append(out, vcs.RevisionFile{Path: path, Data: data})
	}
	return out, nil
}

// ReadCodeownersAt returns one CODEOWNERS file of repo at the exact commit
// sha. path must be exactly `CODEOWNERS`, `.github/CODEOWNERS` or
// `docs/CODEOWNERS`; any other spelling is vcs.ErrPathNotAllowed, checked
// before any request is made.
//
// It applies the same protections as ReadConfigAt. A missing file in a
// commit that was read is vcs.ErrRevisionFileNotFound. A commit the server
// does not have is vcs.ErrRevisionNotFound, which proves nothing about the
// file. The caller decides what a missing file means;
// this method never reads another path or another revision in its place.
func (c *Client) ReadCodeownersAt(ctx context.Context, repo, sha, path string) ([]byte, error) {
	if !codeownersPaths[path] {
		return nil, fmt.Errorf("%q: %w", path, vcs.ErrPathNotAllowed)
	}
	tree, err := c.revisionTree(ctx, repo, sha)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(path, "/")
	for _, dir := range parts[:len(parts)-1] {
		tree, err = c.subtree(ctx, tree, dir)
		if err != nil {
			return nil, fmt.Errorf("%s at %s: %w", path, sha, err)
		}
	}
	entry := findEntry(tree, parts[len(parts)-1])
	if entry == nil {
		return nil, fmt.Errorf("%s at %s: %w", path, sha, vcs.ErrRevisionFileNotFound)
	}
	data, err := c.regularFile(ctx, entry)
	if err != nil {
		return nil, fmt.Errorf("%s at %s: %w", path, sha, err)
	}
	return data, nil
}

// revisionTree returns the root tree entries of repo at the exact commit sha.
func (c *Client) revisionTree(ctx context.Context, repo, sha string) ([]*gh.TreeEntry, error) {
	if !strings.EqualFold(repo, c.owner+"/"+c.repo) {
		return nil, fmt.Errorf("read of %q through a client for %s/%s: %w", repo, c.owner, c.repo, vcs.ErrWrongRepository)
	}
	if !isFullSHA(sha) {
		return nil, fmt.Errorf("%q: %w", sha, vcs.ErrNotExactRevision)
	}
	commit, resp, err := c.gh.Git.GetCommit(ctx, c.owner, c.repo, sha)
	if err != nil {
		if isNotFound(resp) {
			// Not ErrRevisionFileNotFound: no tree was read, so no path
			// is proven absent.
			return nil, fmt.Errorf("commit %s: %w", sha, vcs.ErrRevisionNotFound)
		}
		return nil, fmt.Errorf("get commit %s: %w", sha, err)
	}
	if commit.GetSHA() != sha {
		return nil, fmt.Errorf("asked for commit %s, got %q: %w", sha, commit.GetSHA(), vcs.ErrRevisionMismatch)
	}
	treeSHA := commit.GetTree().GetSHA()
	if !isFullSHA(treeSHA) {
		return nil, fmt.Errorf("commit %s names tree %q: %w", sha, treeSHA, vcs.ErrRevisionMismatch)
	}
	return c.treeEntries(ctx, treeSHA)
}

// treeEntries lists one tree, not its descendants. A truncated listing is
// refused: a file the listing dropped must not read as "absent".
func (c *Client) treeEntries(ctx context.Context, treeSHA string) ([]*gh.TreeEntry, error) {
	tree, _, err := c.gh.Git.GetTree(ctx, c.owner, c.repo, treeSHA, false)
	if err != nil {
		return nil, fmt.Errorf("get tree %s: %w", treeSHA, err)
	}
	if tree.GetSHA() != treeSHA {
		return nil, fmt.Errorf("asked for tree %s, got %q: %w", treeSHA, tree.GetSHA(), vcs.ErrRevisionMismatch)
	}
	if tree.GetTruncated() {
		return nil, fmt.Errorf("tree %s: %w", treeSHA, vcs.ErrIncompleteListing)
	}
	return tree.Entries, nil
}

// subtree returns the entries of the directory name inside tree. name must
// be a real directory: a symlink or submodule with that name is refused.
func (c *Client) subtree(ctx context.Context, tree []*gh.TreeEntry, name string) ([]*gh.TreeEntry, error) {
	entry := findEntry(tree, name)
	if entry == nil {
		return nil, vcs.ErrRevisionFileNotFound
	}
	if entry.GetType() != "tree" || entry.GetMode() != modeDir {
		return nil, fmt.Errorf("%s is not a directory (type %q, mode %q): %w",
			name, entry.GetType(), entry.GetMode(), vcs.ErrNotRegularFile)
	}
	if !isFullSHA(entry.GetSHA()) {
		return nil, fmt.Errorf("%s names tree %q: %w", name, entry.GetSHA(), vcs.ErrRevisionMismatch)
	}
	return c.treeEntries(ctx, entry.GetSHA())
}

// regularFile returns the content of a tree entry that is a regular file,
// after checking its size and that the content hashes to the entry's ID.
func (c *Client) regularFile(ctx context.Context, entry *gh.TreeEntry) ([]byte, error) {
	mode := entry.GetMode()
	if entry.GetType() != "blob" || (mode != modeFile && mode != modeExecutable) {
		// 120000 is a symlink, 160000 (type commit) a submodule, 040000 a
		// directory. None is followed.
		return nil, fmt.Errorf("type %q, mode %q: %w", entry.GetType(), mode, vcs.ErrNotRegularFile)
	}
	if entry.GetSize() > vcs.MaxRevisionFileBytes {
		return nil, fmt.Errorf("%d bytes (max %d): %w", entry.GetSize(), vcs.MaxRevisionFileBytes, vcs.ErrRevisionFileTooLarge)
	}
	id := entry.GetSHA()
	if !isFullSHA(id) {
		return nil, fmt.Errorf("blob ID %q: %w", id, vcs.ErrRevisionMismatch)
	}
	data, err := c.blob(ctx, id)
	if err != nil {
		return nil, err
	}
	if got := gitBlobID(data, len(id)); got != id {
		return nil, fmt.Errorf("blob %s hashes to %s: %w", id, got, vcs.ErrRevisionMismatch)
	}
	return data, nil
}

// blob fetches raw blob content. The body is read through a writer that
// stops at the size cap, so a server that sends more than the tree entry
// declared cannot make reeve buffer it.
func (c *Client) blob(ctx context.Context, id string) ([]byte, error) {
	req, err := c.gh.NewRequest(http.MethodGet, fmt.Sprintf("repos/%s/%s/git/blobs/%s", c.owner, c.repo, id), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github.raw")
	w := &cappedBuffer{max: vcs.MaxRevisionFileBytes}
	if _, err := c.gh.Do(ctx, req, w); err != nil {
		if errors.Is(err, vcs.ErrRevisionFileTooLarge) {
			return nil, fmt.Errorf("blob %s (max %d bytes): %w", id, vcs.MaxRevisionFileBytes, vcs.ErrRevisionFileTooLarge)
		}
		return nil, fmt.Errorf("get blob %s: %w", id, err)
	}
	return w.buf.Bytes(), nil
}

// cappedBuffer is an io.Writer that fails once more than max bytes arrive.
type cappedBuffer struct {
	buf bytes.Buffer
	max int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > b.max {
		return 0, vcs.ErrRevisionFileTooLarge
	}
	return b.buf.Write(p)
}

func findEntry(tree []*gh.TreeEntry, name string) *gh.TreeEntry {
	for _, e := range tree {
		if e.GetPath() == name {
			return e
		}
	}
	return nil
}

// isFullSHA reports whether s is a complete git object ID: 40 lowercase hex
// characters (SHA-1) or 64 (SHA-256 repositories).
func isFullSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// gitBlobID returns the git object ID of data as a blob. idLen picks the
// hash: 40 hex characters is SHA-1, 64 is SHA-256.
func gitBlobID(data []byte, idLen int) string {
	var h hash.Hash
	if idLen == 64 {
		h = sha256.New()
	} else {
		h = sha1.New() // #nosec G401 -- git object ID, see the import comment
	}
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

func isNotFound(resp *gh.Response) bool {
	return resp != nil && resp.StatusCode == http.StatusNotFound
}
