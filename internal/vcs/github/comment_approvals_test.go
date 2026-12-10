package github

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gh "github.com/google/go-github/v66/github"

	"github.com/reeveops/reeve/internal/core/approvals"
	"github.com/reeveops/reeve/internal/vcs"
)

func issueComment(login, assoc, body, typ string, at time.Time) *gh.IssueComment {
	return &gh.IssueComment{
		User:              &gh.User{Login: gh.String(login), Type: gh.String(typ)},
		AuthorAssociation: gh.String(assoc),
		Body:              gh.String(body),
		CreatedAt:         &gh.Timestamp{Time: at},
	}
}

// editedIssueComment is a comment whose updated_at differs from created_at,
// the API signal that the body changed after posting.
func editedIssueComment(login, assoc, body, typ string, at, editedAt time.Time) *gh.IssueComment {
	c := issueComment(login, assoc, body, typ, at)
	c.UpdatedAt = &gh.Timestamp{Time: editedAt}
	return c
}

func defaultTrigger(t *testing.T) (prefixes []string, verb string, allowed map[string]struct{}) {
	t.Helper()
	cfg := vcs.CommentApprovalConfig{
		CommandPrefixes:     []string{"/reeve", "@acme-bot"},
		AllowedAssociations: []string{"OWNER", "MEMBER", "COLLABORATOR"},
	}
	p, v := parseCommentTrigger(cfg)
	return p, v, normalizeAssociations(cfg.AllowedAssociations)
}

const headSHA = "abcdef1234567890abcdef1234567890abcdef12"

func TestCommentApprovals_AuthorizedNonBotCounts(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("reviewer", "MEMBER", "/reeve approve", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("want 1 approval, got %d (%+v)", len(out), out)
	}
	if out[0].Approver != "reviewer" || out[0].Source != approvals.SourcePRComment {
		t.Fatalf("unexpected approval: %+v", out[0])
	}
	// A plain `/reeve approve` is unpinned: it carries no commit binding, so
	// dismiss_on_new_commit (evaluated downstream) can invalidate it.
	if out[0].Pinned {
		t.Fatalf("plain /reeve approve must be unpinned, got Pinned=true (%+v)", out[0])
	}
}

func TestCommentApprovals_ExplicitSHAPinsToHead(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		// Full 40-character HEAD SHA in upper case, with trailing chatter.
		issueComment("reviewer", "MEMBER", "/reeve approve "+strings.ToUpper(headSHA)+" looks good", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("want 1 approval, got %+v", out)
	}
	if !out[0].Pinned {
		t.Fatalf("explicit SHA matching HEAD must be pinned, got %+v", out[0])
	}
	if out[0].CommitSHA != headSHA {
		t.Fatalf("pinned approval must carry the full HEAD SHA, got %q", out[0].CommitSHA)
	}
}

// TestCommentApprovals_ShortPrefixDoesNotPin pins the grind attack fix: a
// 7-character prefix of HEAD must NOT bind the approval to HEAD. Committer
// timestamps are attacker-settable, so a planted approval naming a prefix
// could otherwise be made to match a future malicious HEAD.
func TestCommentApprovals_ShortPrefixDoesNotPin(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		// 7-char prefix of HEAD, mixed case, with trailing chatter.
		issueComment("reviewer", "MEMBER", "/reeve approve "+headSHA[:7]+" looks good", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("want 1 approval (bound to the literal prefix, dismissed downstream), got %+v", out)
	}
	if out[0].CommitSHA != headSHA[:7] {
		t.Fatalf("short prefix must bind to the literal arg, got %q", out[0].CommitSHA)
	}
	if out[0].CommitSHA == headSHA {
		t.Fatal("short prefix must never bind to HEAD")
	}
}

func TestCommentApprovals_ExplicitStaleSHAPinnedButNotHead(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("reviewer", "MEMBER", "/reeve approve deadbeefdeadbeef", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("want 1 approval, got %+v", out)
	}
	// Pinned to a SHA that is not HEAD: downstream dismiss_on_new_commit drops it.
	if !out[0].Pinned {
		t.Fatalf("explicit SHA must be pinned even when stale, got %+v", out[0])
	}
	if out[0].CommitSHA == headSHA {
		t.Fatalf("a non-HEAD SHA must not resolve to HEAD, got %q", out[0].CommitSHA)
	}
}

func TestCommentApprovals_ShortNonMatchingSHANotHead(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		// Any argument that is not the full 40-character HEAD SHA: bound to
		// the literal token, which cannot equal HEAD.
		issueComment("reviewer", "MEMBER", "/reeve approve zzz", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 || !out[0].Pinned || out[0].CommitSHA == headSHA {
		t.Fatalf("short non-matching SHA must be pinned and not HEAD, got %+v", out)
	}
}

// TestCommentApprovals_EditedApprovalComments pins the edit rule: a comment
// whose updated_at differs from created_at is not an approval. An edit can
// change reviewed intent silently - the approval that existed before the edit
// no longer describes what the commenter agreed to. The user is told why,
// with the corrective step, instead of the edit being ignored silently.
func TestCommentApprovals_EditedApprovalComments(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	base := time.Unix(2000, 0)
	edited := time.Unix(2600, 0)
	head := headSHA
	note := fmt.Sprintf("Approval by @reviewer ignored: the comment was edited after posting, and reeve could not confirm @reviewer made every edit. Post a new `/reeve approve %s` comment.", head)

	cases := []struct {
		name      string
		comments  []*gh.IssueComment
		wantCount bool
		wantNotes []string // notes expected in the output
	}{
		{"unedited approval counts", []*gh.IssueComment{
			issueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", base),
		}, true, nil},
		{"edited approval does not count", []*gh.IssueComment{
			editedIssueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", base, edited),
		}, false, []string{note}},
		{"repost after an edit counts", []*gh.IssueComment{
			editedIssueComment("reviewer", "MEMBER", "/reeve approve deadbeefdeadbeef", "User", base, edited),
			issueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", time.Unix(3000, 0)),
		}, true, nil},
		{"edit after an approval supersedes it", []*gh.IssueComment{
			issueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", base),
			editedIssueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", time.Unix(3000, 0), edited),
		}, false, []string{note}},
		{"self-edited approval counts", []*gh.IssueComment{
			withID(editedIssueComment("reviewer", "MEMBER", "/reeve approve "+head, "User", base, edited), 42),
		}, true, nil},
	}
	selfEdited := map[int64]bool{42: true}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := commentApprovals(c.comments, prefixes, verb, allowed, head, selfEdited)
			var counted int
			for _, ap := range out {
				if ap.Note == "" {
					counted++
					if ap.CommitSHA != head {
						t.Errorf("counted approval must be pinned to HEAD, got %q", ap.CommitSHA)
					}
				}
			}
			if c.wantCount && counted != 1 {
				t.Fatalf("want exactly 1 counted approval, got %d (%+v)", counted, out)
			}
			if !c.wantCount && counted != 0 {
				t.Fatalf("edited comment must not count, got %d (%+v)", counted, out)
			}
			var gotNotes []string
			for _, ap := range out {
				if ap.Note != "" {
					gotNotes = append(gotNotes, ap.Note)
				}
			}
			if len(gotNotes) != len(c.wantNotes) {
				t.Fatalf("got notes %v, want %v", gotNotes, c.wantNotes)
			}
			for i, want := range c.wantNotes {
				if gotNotes[i] != want {
					t.Fatalf("note = %q, want %q", gotNotes[i], want)
				}
			}
		})
	}
}

func TestCommentApprovals_UnauthorizedAssociationRejected(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		// NONE / CONTRIBUTOR are not in the allowlist: must NOT count.
		issueComment("outsider", "NONE", "/reeve approve", "User", time.Unix(2000, 0)),
		issueComment("drive-by", "CONTRIBUTOR", "@acme-bot approve", "User", time.Unix(2001, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 0 {
		t.Fatalf("unauthorized commenters must not approve, got %+v", out)
	}
}

func TestCommentApprovals_BotRejected(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("reeve[bot]", "MEMBER", "/reeve approve", "Bot", time.Unix(2000, 0)),
		issueComment("github-actions[bot]", "MEMBER", "/reeve approve", "User", time.Unix(2001, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 0 {
		t.Fatalf("bot comments must not approve (self-trigger guard), got %+v", out)
	}
}

func TestCommentApprovals_NonCommandIgnored(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("a", "MEMBER", "looks good, approving", "User", time.Unix(2000, 0)),
		issueComment("b", "MEMBER", "/reeve preview", "User", time.Unix(2001, 0)),
		issueComment("c", "MEMBER", "please /reeve approve this", "User", time.Unix(2002, 0)), // prefix not first token
		issueComment("d", "MEMBER", "/reeve", "User", time.Unix(2003, 0)),                     // no verb
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 0 {
		t.Fatalf("only a first-token `<prefix> approve` counts, got %+v", out)
	}
}

func TestCommentApprovals_MentionPrefixAndCaseInsensitiveVerb(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("m", "OWNER", "@acme-bot Approve", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("@acme-bot Approve should count, got %+v", out)
	}
}

func TestCommentApprovals_DedupPerCommenter(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("reviewer", "MEMBER", "/reeve approve", "User", time.Unix(2000, 0)),
		issueComment("reviewer", "MEMBER", "/reeve approve", "User", time.Unix(3000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("same commenter approving twice must yield one approval, got %+v", out)
	}
}

// The re-approval scenario: a commenter approves an old SHA, a new commit
// lands, and they re-approve naming the new HEAD. The LATEST comment must win
// so its approval carries the current HEAD - otherwise dismiss_on_new_commit
// dismisses the stale one and the gate can never be re-satisfied by comment.
func TestCommentApprovals_LatestCommentWinsAfterNewCommit(t *testing.T) {
	prefixes, verb, allowed := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("reviewer", "MEMBER", "/reeve approve deadbeefdeadbeef", "User", time.Unix(2000, 0)), // stale SHA
		issueComment("reviewer", "MEMBER", "/reeve approve "+headSHA, "User", time.Unix(3000, 0)),         // current HEAD
	}
	out := commentApprovals(comments, prefixes, verb, allowed, headSHA, nil)
	if len(out) != 1 {
		t.Fatalf("want one approval, got %+v", out)
	}
	if out[0].CommitSHA != headSHA {
		t.Fatalf("latest comment must win (bound to HEAD), got %q", out[0].CommitSHA)
	}
}

func TestCommentApprovals_EmptyAllowlistDeniesAll(t *testing.T) {
	prefixes, verb, _ := defaultTrigger(t)
	comments := []*gh.IssueComment{
		issueComment("owner", "OWNER", "/reeve approve", "User", time.Unix(2000, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, map[string]struct{}{}, headSHA, nil)
	if len(out) != 0 {
		t.Fatalf("empty allowlist must deny everything (fail closed), got %+v", out)
	}
}

// TestResolveApprovedCommit pins the commit binding rule: pinning happens
// ONLY when the commenter named the full 40-character HEAD SHA. A prefix of
// HEAD — even 39 of 40 characters — is bound to the literal argument, so it
// never matches a future HEAD and is dismissed as stale.
//
// The old rule accepted any 7+ character prefix of HEAD as a binding to HEAD.
// That let an approval be planted for a commit that did not exist yet: committer
// timestamps are attacker-settable, so a 7-character SHA prefix can be ground
// for ~2^28 work, and a comment approving that prefix would later bind to the
// malicious commit once it became HEAD.
func TestResolveApprovedCommit(t *testing.T) {
	cases := []struct {
		name       string
		arg        string
		head       string
		wantSHA    string
		wantPinned bool
	}{
		{"bare is unpinned", "", headSHA, "", false},
		{"full head pins", headSHA, headSHA, headSHA, true},
		{"full head uppercase pins", strings.ToUpper(headSHA), headSHA, headSHA, true},
		{"7-char prefix of head is stale", headSHA[:7], headSHA, headSHA[:7], true},
		{"39-char prefix of head is stale", headSHA[:39], headSHA, headSHA[:39], true},
		{"non-matching long sha is pinned-stale", "0000000deadbeef", headSHA, "0000000deadbeef", true},
		{"too-short arg is stale", "abc", headSHA, "abc", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sha, pinned := resolveApprovedCommit(c.arg, c.head)
			if sha != c.wantSHA || pinned != c.wantPinned {
				t.Fatalf("resolveApprovedCommit(%q,%q) = (%q,%v), want (%q,%v)", c.arg, c.head, sha, pinned, c.wantSHA, c.wantPinned)
			}
		})
	}
}

// The zero-config fallback accepts the slash style only. "@reeve" is a real
// GitHub account, so a default that accepted it made every mention-style
// command notify a stranger who has nothing to do with the repo.
func TestParseCommentTrigger_DefaultsToSlashStyleOnly(t *testing.T) {
	prefixes, verb := parseCommentTrigger(vcs.CommentApprovalConfig{})
	if verb != "approve" {
		t.Fatalf("default verb = %q, want approve", verb)
	}
	if len(prefixes) != 1 || prefixes[0] != "/reeve" {
		t.Fatalf("default prefixes = %v, want [/reeve] only", prefixes)
	}
}

// Opting the mention style back in still works - the default changed, the
// capability did not.
func TestParseCommentTrigger_MentionStyleIsOptIn(t *testing.T) {
	prefixes, _ := parseCommentTrigger(vcs.CommentApprovalConfig{
		CommandPrefixes: []string{"/reeve", "@acme-bot"},
	})
	got := map[string]bool{}
	for _, p := range prefixes {
		got[p] = true
	}
	if !got["@acme-bot"] || !got["/reeve"] {
		t.Fatalf("configured prefixes must be honored, got %v", prefixes)
	}
}

func TestParseCommentTrigger_CustomCommand(t *testing.T) {
	cfg := vcs.CommentApprovalConfig{Command: "!bot ok", CommandPrefixes: []string{"/reeve"}}
	prefixes, verb := parseCommentTrigger(cfg)
	if verb != "ok" {
		t.Fatalf("verb from custom command = %q, want ok", verb)
	}
	got := map[string]bool{}
	for _, p := range prefixes {
		got[p] = true
	}
	if !got["!bot"] || !got["/reeve"] {
		t.Fatalf("prefixes should union command's first token and CommandPrefixes, got %v", prefixes)
	}
}

func TestCommentApprovals_EditedNoteUsesConfiguredCommand(t *testing.T) {
	t.Parallel()
	cfg := vcs.CommentApprovalConfig{
		Command:             "/ops ship",
		CommandPrefixes:     []string{"/reeve", "@acme-bot"},
		AllowedAssociations: []string{"MEMBER"},
	}
	prefixes, verb := parseCommentTrigger(cfg)
	if prefixes[0] != "/ops" {
		t.Fatalf("configured command prefix must come first, got %v", prefixes)
	}
	comments := []*gh.IssueComment{
		editedIssueComment("reviewer", "MEMBER", "/ops ship "+headSHA, "User", time.Unix(2000, 0), time.Unix(2600, 0)),
	}
	out := commentApprovals(comments, prefixes, verb, normalizeAssociations(cfg.AllowedAssociations), headSHA, nil)
	want := "Post a new `/ops ship " + headSHA + "` comment."
	if len(out) != 1 || !strings.Contains(out[0].Note, want) {
		t.Fatalf("note must name the configured command %q, got %+v", want, out)
	}
}

func withID(c *gh.IssueComment, id int64) *gh.IssueComment {
	c.ID = gh.Int64(id)
	c.NodeID = gh.String(fmt.Sprintf("IC_%d", id))
	return c
}

// selfEditedComments trusts an edited comment only when GitHub's edit history
// shows the commenter made every edit. Anyone with write access can edit
// another user's comment, so an edit by someone else, an unknown editor, an
// over-long history or an API failure must all leave the comment refused.
func TestSelfEditedComments(t *testing.T) {
	t.Parallel()
	base, edited := time.Unix(2000, 0), time.Unix(2600, 0)
	comments := []*gh.IssueComment{
		withID(editedIssueComment("reviewer", "MEMBER", "/reeve approve", "User", base, edited), 1),
		withID(editedIssueComment("reviewer", "MEMBER", "/reeve approve", "User", base, edited), 2),
		withID(editedIssueComment("reviewer", "MEMBER", "/reeve approve", "User", base, edited), 3),
		withID(editedIssueComment("reviewer", "MEMBER", "/reeve approve", "User", base, edited), 4),
		withID(issueComment("reviewer", "MEMBER", "/reeve approve", "User", base), 5),
	}
	const resp = `{"data":{"nodes":[
		{"id":"IC_1","author":{"login":"reviewer"},"userContentEdits":{"totalCount":2,"nodes":[{"editor":{"login":"reviewer"}},{"editor":{"login":"reviewer"}}]}},
		{"id":"IC_2","author":{"login":"reviewer"},"userContentEdits":{"totalCount":2,"nodes":[{"editor":{"login":"reviewer"}},{"editor":{"login":"pr-author"}}]}},
		{"id":"IC_3","author":{"login":"reviewer"},"userContentEdits":{"totalCount":1,"nodes":[{"editor":null}]}},
		{"id":"IC_4","author":{"login":"reviewer"},"userContentEdits":{"totalCount":101,"nodes":[{"editor":{"login":"reviewer"}}]}}
	]}}`
	var gotQuery string
	mux := http.NewServeMux()
	mux.HandleFunc("/graphql", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotQuery = string(b)
		fmt.Fprint(w, resp)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	got := newFakeClient(t, srv).selfEditedComments(context.Background(), comments)
	if !got[1] || got[2] || got[3] || got[4] || got[5] {
		t.Fatalf("self-edited = %v, want only comment 1", got)
	}
	if strings.Contains(gotQuery, "IC_5") {
		t.Fatalf("an unedited comment must not be looked up: %s", gotQuery)
	}

	broken := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusBadGateway)
	}))
	t.Cleanup(broken.Close)
	if got := newFakeClient(t, broken).selfEditedComments(context.Background(), comments); len(got) != 0 {
		t.Fatalf("an API failure must trust no edit, got %v", got)
	}
}
