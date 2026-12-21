// Package github implements the VCS adapter for GitHub. Phase 1 scope:
// read PR metadata, list changed files, upsert a marker-identified PR
// comment. ListReviews / checks / CODEOWNERS land in Phase 2.
package github

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"

	gh "github.com/google/go-github/v66/github"
	"golang.org/x/oauth2"

	"github.com/reeveops/reeve/internal/vcs"
)

// Client wraps a go-github Client. Authentication is via personal access
// token / GITHUB_TOKEN. GitHub App auth lands in Phase 4.
type Client struct {
	gh    *gh.Client
	owner string
	repo  string
	// commentAuthor is the login from --comment-author. The workflow sets it,
	// so it is trusted as-is.
	commentAuthor string
	// configCommentAuthor is the login from comments.author. The PR head can
	// edit that file, so it is used only for a PR that leaves .reeve config
	// untouched. See authenticatedCommentAuthor.
	configCommentAuthor string
	// configAuthorTrusted caches, per PR number, whether configCommentAuthor
	// may be used for that PR.
	configAuthorTrusted sync.Map

	commentMu    sync.Mutex
	commentCache map[int][]*gh.IssueComment
}

// publicAPIURL is github.com's REST endpoint - the default when
// GITHUB_API_URL is unset (or points at github.com, as Actions sets it).
const publicAPIURL = "https://api.github.com"

// New returns a Client. If token is empty, an unauthenticated client is
// returned - useful only for public-repo reads in tests.
//
// The API base URL honors GITHUB_API_URL (set by the Actions runner on both
// github.com and GitHub Enterprise Server), so GHES installs work without
// extra config. All requests go through a rate-limit-aware transport - see
// retryTransport.
func New(ctx context.Context, token, owner, repo string, opts ...Option) (*Client, error) {
	if owner == "" || repo == "" {
		return nil, errors.New("github: owner and repo required")
	}
	var httpClient *http.Client
	if token != "" {
		src := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})
		httpClient = oauth2.NewClient(ctx, src)
		// Wrap OUTSIDE oauth2 so each retry re-passes through auth.
		httpClient.Transport = newRetryTransport(httpClient.Transport)
	} else {
		httpClient = &http.Client{Transport: newRetryTransport(nil)}
	}
	ghc := gh.NewClient(httpClient)
	if base := apiBaseURL(); base != "" {
		var err error
		// Upload URL is unused by reeve; passing the API base keeps the
		// client consistent if an upload path ever appears.
		ghc, err = ghc.WithEnterpriseURLs(base, base)
		if err != nil {
			return nil, fmt.Errorf("github: invalid GITHUB_API_URL %q: %w", os.Getenv("GITHUB_API_URL"), err)
		}
	}
	client := &Client{gh: ghc, owner: owner, repo: repo}
	for _, opt := range opts {
		opt(client)
	}
	return client, nil
}

// Option configures a Client at construction.
type Option func(*Client)

// WithCommentAuthor declares the login the token writes comments as, from
// --comment-author. It outranks every other source.
func WithCommentAuthor(login string) Option {
	return func(c *Client) { c.commentAuthor = strings.TrimSpace(login) }
}

// WithConfigCommentAuthor declares the login from comments.author. It is used
// only for a PR that does not change .reeve config, because the PR head could
// otherwise name another account and have reeve edit that account's comments.
func WithConfigCommentAuthor(login string) Option {
	return func(c *Client) { c.configCommentAuthor = strings.TrimSpace(login) }
}

// apiBaseURL returns the non-default API base URL from GITHUB_API_URL, or
// "" when the public github.com endpoint applies.
func apiBaseURL() string {
	u := strings.TrimRight(strings.TrimSpace(os.Getenv("GITHUB_API_URL")), "/")
	if u == "" || u == publicAPIURL {
		return ""
	}
	return u
}

// Capabilities returns GitHub's supported comment features.
func (c *Client) Capabilities() vcs.CommentCapabilities {
	return vcs.CommentCapabilities{SupportsEdit: true}
}

// GetPR returns the normalized PR shape.
func (c *Client) GetPR(ctx context.Context, number int) (*vcs.PR, error) {
	pr, _, err := c.gh.PullRequests.Get(ctx, c.owner, c.repo, number)
	if err != nil {
		return nil, err
	}
	out := &vcs.PR{
		Number:  pr.GetNumber(),
		HeadSHA: pr.GetHead().GetSHA(),
		BaseRef: pr.GetBase().GetRef(),
		// One response carries head SHA, base SHA and both repositories, so
		// they describe one snapshot of the PR.
		BaseSHA:  pr.GetBase().GetSHA(),
		BaseRepo: pr.GetBase().GetRepo().GetFullName(),
		HeadRepo: pr.GetHead().GetRepo().GetFullName(),
		Title:    pr.GetTitle(),
		Author:   pr.GetUser().GetLogin(),
		IsDraft:  pr.GetDraft(),
		OpenedAt: pr.GetCreatedAt().Format("2006-01-02T15:04:05Z"),
		URL:      pr.GetHTMLURL(),
	}
	// IsFork: head repo full name differs from base repo full name.
	if pr.GetHead() != nil && pr.GetHead().GetRepo() != nil && pr.GetBase() != nil && pr.GetBase().GetRepo() != nil {
		out.IsFork = pr.GetHead().GetRepo().GetFullName() != pr.GetBase().GetRepo().GetFullName()
	}
	// RepoPrivate: the base repo's visibility gates the approvals safety
	// default. GetPrivate() is false for public (and unset) repos, which is
	// the fail-closed (stricter) direction.
	if pr.GetBase() != nil && pr.GetBase().GetRepo() != nil {
		out.RepoPrivate = pr.GetBase().GetRepo().GetPrivate()
	}
	return out, nil
}

// ListChangedFiles returns the file paths changed in the PR.
func (c *Client) ListChangedFiles(ctx context.Context, number int) ([]string, error) {
	var out []string
	opt := &gh.ListOptions{PerPage: 100}
	for {
		files, resp, err := c.gh.PullRequests.ListFiles(ctx, c.owner, c.repo, number, opt)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.GetFilename() != "" {
				out = append(out, f.GetFilename())
			}
		}
		if resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	return out, nil
}

// PostComment always creates a new PR comment.
func (c *Client) PostComment(ctx context.Context, number int, body string) error {
	c.commentMu.Lock()
	defer c.commentMu.Unlock()
	created, _, err := c.gh.Issues.CreateComment(ctx, c.owner, c.repo, number, &gh.IssueComment{Body: gh.String(body)})
	if err != nil {
		return err
	}
	if _, cached := c.commentCache[number]; !cached {
		return nil
	}
	if created == nil || created.GetID() == 0 {
		delete(c.commentCache, number)
		return nil
	}
	c.commentCache[number] = append(c.commentCache[number], cloneIssueComment(created))
	return nil
}

// UpsertComment finds reeve's existing PR comment by marker substring and
// edits it; creates a new one if none exists.
func (c *Client) UpsertComment(ctx context.Context, number int, body, marker string) error {
	if marker == "" {
		return errors.New("marker is required")
	}
	c.commentMu.Lock()
	defer c.commentMu.Unlock()
	return c.upsertCommentLocked(ctx, number, body, marker, true)
}

func (c *Client) upsertCommentLocked(ctx context.Context, number int, body, marker string, refreshOnNotFound bool) error {
	comments, err := c.issueCommentsLocked(ctx, number, false)
	if err != nil {
		return err
	}
	// Marker comments are reeve's; ONLY the account the token authenticates
	// as may be edited. The previous behavior matched any comment whose body
	// contained the marker and rewrote it, so a foreign comment quoting the
	// marker (e.g. a maintainer quoting the board) was destroyed. Identity
	// resolution failing fails the upsert closed: without it reeve cannot
	// tell its own comments from anyone else's. This is NOT a guess: an
	// unresolved author (e.g. /user unavailable under an App installation
	// token) is logged loudly and the write is refused - a wrong guess
	// posts a duplicate comment on every run.
	author, aerr := c.authenticatedCommentAuthor(ctx, number)
	if aerr != nil {
		slog.Error("comment author could not be determined; refusing to write comments (set comments.author or --comment-author)", "err", aerr)
		return aerr
	}
	for _, cm := range comments {
		if !strings.Contains(cm.GetBody(), marker) {
			continue
		}
		if login := cm.GetUser().GetLogin(); !strings.EqualFold(login, author) {
			slog.Warn("marker comment belongs to another author; leaving it alone",
				"author", login, "marker", marker, "pr", number)
			continue
		}
		edited, resp, err := c.gh.Issues.EditComment(ctx, c.owner, c.repo, cm.GetID(), &gh.IssueComment{Body: gh.String(body)})
		if err == nil {
			c.updateCachedCommentLocked(number, cm.GetID(), body, edited)
			return nil
		}
		if refreshOnNotFound && resp != nil && resp.StatusCode == http.StatusNotFound {
			if _, err := c.issueCommentsLocked(ctx, number, true); err != nil {
				return err
			}
			return c.upsertCommentLocked(ctx, number, body, marker, false)
		}
		return err
	}
	created, _, err := c.gh.Issues.CreateComment(ctx, c.owner, c.repo, number, &gh.IssueComment{Body: gh.String(body)})
	if err != nil {
		return err
	}
	if created == nil || created.GetID() == 0 {
		delete(c.commentCache, number)
		return nil
	}
	c.commentCache[number] = append(c.commentCache[number], cloneIssueComment(created))
	return nil
}

// issueCommentsLocked returns one cached, paginated comment snapshot per PR.
// The caller must hold commentMu.
func (c *Client) issueCommentsLocked(ctx context.Context, number int, refresh bool) ([]*gh.IssueComment, error) {
	if !refresh && c.commentCache != nil {
		if comments, ok := c.commentCache[number]; ok {
			return cloneIssueComments(comments), nil
		}
	}
	var out []*gh.IssueComment
	opt := &gh.IssueListCommentsOptions{ListOptions: gh.ListOptions{PerPage: 100}}
	for {
		comments, resp, err := c.gh.Issues.ListComments(ctx, c.owner, c.repo, number, opt)
		if err != nil {
			return nil, fmt.Errorf("list comments: %w", err)
		}
		out = append(out, comments...)
		if resp.NextPage == 0 {
			break
		}
		opt.Page = resp.NextPage
	}
	if c.commentCache == nil {
		c.commentCache = make(map[int][]*gh.IssueComment)
	}
	c.commentCache[number] = cloneIssueComments(out)
	return cloneIssueComments(out), nil
}

// DeleteCommentsByMarkerPrefix deletes the PR comments whose body carries a
// marker starting with prefix and whose part ordinal is above keepThrough.
//
// A board that shrinks - fewer stacks, so fewer comments - must remove the parts
// it no longer writes. A stale part left behind keeps claiming stacks the
// current run does not have, and nothing else would ever touch it: markers are
// found by match, and a marker nobody writes is a marker nobody edits.
func (c *Client) DeleteCommentsByMarkerPrefix(ctx context.Context, number int, prefix string, keepThrough int) (int, error) {
	if prefix == "" {
		return 0, errors.New("marker prefix is required")
	}
	author, err := c.authenticatedCommentAuthor(ctx, number)
	if err != nil {
		slog.Error("comment author could not be determined; refusing to write comments", "err", err)
		return 0, err
	}
	c.commentMu.Lock()
	defer c.commentMu.Unlock()
	var stale []int64
	comments, err := c.issueCommentsLocked(ctx, number, false)
	if err != nil {
		return 0, err
	}
	for _, cm := range comments {
		if !strings.EqualFold(cm.GetUser().GetLogin(), author) {
			continue
		}
		part, ok := partOrdinal(cm.GetBody(), prefix)
		if ok && part > keepThrough {
			stale = append(stale, cm.GetID())
		}
	}
	deleted := 0
	for _, id := range stale {
		if _, err := c.gh.Issues.DeleteComment(ctx, c.owner, c.repo, id); err != nil {
			// Report what did get removed alongside the failure: a partial
			// sweep still narrows the stale set, and the caller logs rather
			// than failing the run over it.
			return deleted, fmt.Errorf("delete comment %d: %w", id, err)
		}
		c.removeCachedCommentLocked(number, id)
		deleted++
	}
	return deleted, nil
}

func (c *Client) removeCachedCommentLocked(number int, id int64) {
	comments := c.commentCache[number]
	for i, cm := range comments {
		if cm.GetID() == id {
			updated := make([]*gh.IssueComment, 0, len(comments)-1)
			updated = append(updated, comments[:i]...)
			updated = append(updated, comments[i+1:]...)
			c.commentCache[number] = updated
			return
		}
	}
}

func (c *Client) updateCachedCommentLocked(number int, id int64, body string, edited *gh.IssueComment) {
	comments, ok := c.commentCache[number]
	if !ok {
		return
	}
	for i, cm := range comments {
		if cm.GetID() != id {
			continue
		}
		updated := cloneIssueComment(cm)
		updated.Body = gh.String(body)
		if edited != nil && edited.User != nil {
			updated.User = edited.User
		}
		comments[i] = updated
		return
	}
}

func cloneIssueComments(comments []*gh.IssueComment) []*gh.IssueComment {
	cloned := make([]*gh.IssueComment, len(comments))
	for i, comment := range comments {
		cloned[i] = cloneIssueComment(comment)
	}
	return cloned
}

func cloneIssueComment(comment *gh.IssueComment) *gh.IssueComment {
	if comment == nil {
		return nil
	}
	cloned := *comment
	return &cloned
}

// authenticatedCommentAuthor identifies the account whose token writes reeve
// comments on PR number. Precedence, highest first:
//  1. --comment-author (WithCommentAuthor).
//  2. comments.author (WithConfigCommentAuthor), only when the PR changes no
//     .reeve/*.yaml or .reeve/*.yml file. A PR that edits its own config
//     could otherwise name another account. If the changed files cannot be
//     listed, the value is not used.
//  3. The default Actions token: the action sets REEVE_TOKEN_IS_DEFAULT=true
//     when github-token is the runner's github.token, which always writes as
//     github-actions[bot]. /user is not called.
//  4. /user: user tokens return the user, App installation tokens return the
//     app's bot user (`<slug>[bot]`).
//
// When none resolve, the caller refuses the write with CommentAuthorError. A
// guessed author would post a duplicate comment on every run.
func (c *Client) authenticatedCommentAuthor(ctx context.Context, number int) (string, error) {
	if c.commentAuthor != "" {
		return c.commentAuthor, nil
	}
	if c.configCommentAuthor != "" && c.configAuthorUsable(ctx, number) {
		return c.configCommentAuthor, nil
	}
	// The default GITHUB_TOKEN always writes as github-actions[bot]: this is
	// a property of the token kind the action detected, not a guess to fall
	// back on when /user is unreachable.
	if os.Getenv("REEVE_TOKEN_IS_DEFAULT") == "true" {
		return "github-actions[bot]", nil
	}
	user, _, err := c.gh.Users.Get(ctx, "")
	if err == nil && user.GetLogin() != "" {
		return user.GetLogin(), nil
	}
	if err == nil {
		err = errors.New("authenticated user response had no login")
	}
	// Typed refusal: callers can errors.As it; the text names the fix.
	return "", &CommentAuthorError{cause: err}
}

// configAuthorUsable reports whether comments.author may be used on PR
// number: true only when the PR changes no .reeve config file. A failed file
// listing returns false, so the value is never used unchecked.
func (c *Client) configAuthorUsable(ctx context.Context, number int) bool {
	if v, ok := c.configAuthorTrusted.Load(number); ok {
		return v.(bool)
	}
	changed, err := c.ListChangedFiles(ctx, number)
	atLimit := len(changed) >= maxListedPRFiles
	usable := err == nil && !atLimit && len(reeveConfigPaths(changed)) == 0
	switch {
	case err != nil:
		slog.Warn("comments.author not used: the PR's changed files could not be listed, so the value cannot be trusted; set --comment-author in the workflow to pin it",
			"pr", number, "err", err)
	case atLimit:
		slog.Warn("comments.author not used: the PR lists 3000 or more files, the most GitHub returns, so a .reeve config change can be past the limit; set --comment-author in the workflow to pin it",
			"pr", number, "files", len(changed))
	case !usable:
		slog.Warn("comments.author not used: this PR changes .reeve config, so the PR could name another account; set --comment-author in the workflow to pin it",
			"pr", number, "paths", reeveConfigPaths(changed))
	}
	c.configAuthorTrusted.Store(number, usable)
	return usable
}

// maxListedPRFiles is the most files GitHub's PR files API returns. A list
// of this length can be cut short, so it cannot show that config is unchanged.
const maxListedPRFiles = 3000

// reeveConfigPaths returns the .reeve/*.yaml and .reeve/*.yml paths in files.
func reeveConfigPaths(files []string) []string {
	var out []string
	for _, f := range files {
		f = strings.TrimPrefix(f, "/")
		if strings.HasPrefix(f, ".reeve/") && (strings.HasSuffix(f, ".yaml") || strings.HasSuffix(f, ".yml")) {
			out = append(out, f)
		}
	}
	return out
}

// CommentAuthorError is the typed refusal when the comment author cannot be
// determined: the comment write is refused (never guessed - the old
// github-actions[bot] assumption was wrong for App installation tokens)
// and the text names the explicit setting that fixes it. The default-token
// path never reaches it: the action declares its author.
type CommentAuthorError struct {
	cause error
}

func (e *CommentAuthorError) Error() string {
	return "comment write refused: the authenticated comment author could not be determined (set comments.author or --comment-author)"
}

func (e *CommentAuthorError) Unwrap() error { return e.cause }

// partOrdinal extracts a board part's ordinal from a comment body, given the
// board's marker prefix. Part 1 carries the bare marker and reports 1.
func partOrdinal(body, prefix string) (int, bool) {
	i := strings.Index(body, prefix)
	if i < 0 {
		return 0, false
	}
	rest := body[i+len(prefix):]
	end := strings.Index(rest, "-->")
	if end < 0 {
		return 0, false
	}
	suffix := strings.TrimSpace(rest[:end])
	if suffix == "" {
		return 1, true // the bare board marker: part 1
	}
	var n int
	if _, err := fmt.Sscanf(suffix, ":part%d", &n); err != nil || n < 2 {
		return 0, false
	}
	return n, true
}
