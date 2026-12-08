package approvals

import (
	"testing"
	"time"
)

func TestSourceEnablement_DefaultIsPRReviewOnly(t *testing.T) {
	// No sources block: pr_review on, pr_comment off - identical to prior
	// behavior for existing configs.
	var cfg Config
	if !cfg.PRReviewEnabled() {
		t.Error("pr_review must be on by default")
	}
	if cfg.PRCommentEnabled() {
		t.Error("pr_comment must be off unless opted in")
	}
	if cfg.CommentCommand() != DefaultCommentCommand {
		t.Errorf("default comment command = %q, want %q", cfg.CommentCommand(), DefaultCommentCommand)
	}
}

func TestSourceEnablement_ExplicitToggles(t *testing.T) {
	cfg := Config{Sources: []SourceConfig{
		{Type: SourcePRReview, Enabled: false},
		{Type: SourcePRComment, Enabled: true, Command: "/reeve approve"},
	}}
	if cfg.PRReviewEnabled() {
		t.Error("explicit pr_review enabled:false must disable it")
	}
	if !cfg.PRCommentEnabled() {
		t.Error("explicit pr_comment enabled:true must enable it")
	}
	if cfg.CommentCommand() != "/reeve approve" {
		t.Errorf("comment command = %q", cfg.CommentCommand())
	}
}

func TestSourceEnablement_PRCommentListedButDisabled(t *testing.T) {
	cfg := Config{Sources: []SourceConfig{
		{Type: SourcePRComment, Enabled: false},
	}}
	if !cfg.PRReviewEnabled() {
		t.Error("pr_review not mentioned should remain on by default")
	}
	if cfg.PRCommentEnabled() {
		t.Error("pr_comment enabled:false must stay off")
	}
}

func TestMergeApprovals_Concatenates(t *testing.T) {
	a := []Approval{{Approver: "alice", Source: SourcePRReview}}
	b := []Approval{{Approver: "bob", Source: SourcePRComment}}
	got := MergeApprovals(a, b, nil)
	if len(got) != 2 {
		t.Fatalf("merge len = %d, want 2", len(got))
	}
}

// The union must count a human who approves via BOTH a review and a comment
// exactly once toward required_approvals.
func TestEvaluate_DedupAcrossSources(t *testing.T) {
	head := "sha1"
	pr := PR{Number: 1, HeadSHA: head, Author: "author", RepoPrivate: true}
	one := 1
	rules := Rules{RequiredApprovals: one}
	merged := MergeApprovals(
		[]Approval{{Source: SourcePRReview, Approver: "sameperson", CommitSHA: head, SubmittedAt: time.Now()}},
		[]Approval{{Source: SourcePRComment, Approver: "sameperson", CommitSHA: head, SubmittedAt: time.Now()}},
	)
	res := Evaluate(rules, merged, pr, nil, pr.Author, time.Now())
	if res.Got != 1 {
		t.Fatalf("same human via two sources must count once; Got=%d trace=%v", res.Got, res.Trace)
	}
	if !res.Satisfied {
		t.Fatalf("one distinct approver should satisfy required_approvals=1; trace=%v", res.Trace)
	}
}

// A `/reeve approve` from the PR author never self-approves - the non-author
// rule applies uniformly to comment approvals.
func TestEvaluate_CommentAuthorSelfApprovalIgnored(t *testing.T) {
	head := "sha1"
	pr := PR{Number: 1, HeadSHA: head, Author: "author"}
	rules := Rules{RequiredApprovals: 1}
	appr := []Approval{{Source: SourcePRComment, Approver: "author", CommitSHA: head, SubmittedAt: time.Now()}}
	res := Evaluate(rules, appr, pr, nil, pr.Author, time.Now())
	if res.Satisfied {
		t.Fatalf("author's own /reeve approve must not satisfy the gate; trace=%v", res.Trace)
	}
}

// dismiss_on_new_commit invalidates a comment approval stamped with an older
// commit, exactly as it does a stale review.
func TestEvaluate_DismissOnNewCommitAppliesToComments(t *testing.T) {
	pr := PR{Number: 1, HeadSHA: "sha2", Author: "author", RepoPrivate: true}
	rules := Rules{RequiredApprovals: 1, DismissOnNewCommit: true}
	appr := []Approval{{Source: SourcePRComment, Approver: "reviewer", CommitSHA: "sha1", SubmittedAt: time.Now(), Pinned: true}}
	res := Evaluate(rules, appr, pr, nil, pr.Author, time.Now())
	if res.Satisfied {
		t.Fatalf("comment approval on old commit must be dismissed under dismiss_on_new_commit; trace=%v", res.Trace)
	}
	// Same approval on current HEAD counts.
	appr[0].CommitSHA = "sha2"
	res = Evaluate(rules, appr, pr, nil, pr.Author, time.Now())
	if !res.Satisfied {
		t.Fatalf("comment approval on current HEAD should count; trace=%v", res.Trace)
	}
}

// TestEvaluateApprovalBinding covers every approval_binding against the three
// approval shapes that matter after a new commit: a plain `/reeve approve`, a
// pinned approval on an older commit whose PR changes match HEAD (a base
// merge), and one whose changes differ.
func TestEvaluateApprovalBinding(t *testing.T) {
	t.Parallel()
	const head = "hhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhhh"
	const merged = "mmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmmm" // approved, then base merged in
	const edited = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee" // approved, then the PR changed
	plain := Approval{Source: SourcePRComment, Approver: "reviewer", SubmittedAt: time.Now()}
	sameChanges := Approval{Source: SourcePRReview, Approver: "reviewer", CommitSHA: merged, Pinned: true, SubmittedAt: time.Now()}
	changed := Approval{Source: SourcePRComment, Approver: "reviewer", CommitSHA: edited, Pinned: true, SubmittedAt: time.Now()}

	tests := []struct {
		name     string
		binding  ApprovalBinding
		private  bool
		approval Approval
		want     bool
		trace    string
		fork     bool
	}{
		{"standard counts a plain approve", BindingStandard, false, plain, true, "", false},
		{"standard keeps an approval across a base merge", BindingStandard, true, sameChanges, true, "kept reviewer", false},
		{"standard dismisses an approval when the PR changed", BindingStandard, true, changed, false, "with different PR changes", false},
		{"sha refuses a plain approve", BindingSHA, true, plain, false, "this rule sets approval_binding: sha", false},
		{"sha keeps an approval across a base merge", BindingSHA, true, sameChanges, true, "kept reviewer", false},
		{"sha dismisses an approval when the PR changed", BindingSHA, true, changed, false, "with different PR changes", false},
		{"strict_sha refuses a plain approve", BindingStrictSHA, true, plain, false, "this rule sets approval_binding: strict_sha", false},
		{"strict_sha dismisses an approval across a base merge", BindingStrictSHA, true, sameChanges, false, "approval_binding: strict_sha requires approval of HEAD", false},
		{"default on a private repo is standard", BindingDefault, true, plain, true, "", false},
		{"default on a public repo is standard", BindingDefault, false, plain, true, "", false},
		{"default on a public repo keeps a base merge", BindingDefault, false, sameChanges, true, "kept reviewer", false},
		{name: "default on a fork is sha", binding: BindingDefault, approval: plain, want: false, trace: "fork PRs default to approval_binding: sha", fork: true},
		{name: "default on a fork keeps a base merge", binding: BindingDefault, approval: sameChanges, want: true, trace: "kept reviewer", fork: true},
		{name: "explicit standard on a fork counts a plain approve", binding: BindingStandard, approval: plain, want: true, fork: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pr := PR{Number: 1, HeadSHA: head, Author: "author", RepoPrivate: tt.private, IsFork: tt.fork, SameChanges: map[string]bool{merged: true}}
			rules := Rules{RequiredApprovals: 1, DismissOnNewCommit: true, Binding: tt.binding, Approvers: []string{"reviewer"}}
			res := Evaluate(rules, []Approval{tt.approval}, pr, nil, pr.Author, time.Now())
			if res.Satisfied != tt.want {
				t.Fatalf("satisfied = %v, want %v; trace=%v", res.Satisfied, tt.want, res.Trace)
			}
			if tt.trace != "" && !traceContains(res.Trace, tt.trace) {
				t.Fatalf("trace missing %q: %v", tt.trace, res.Trace)
			}
		})
	}
}

// With dismiss_on_new_commit off, approval_binding does not apply: every
// approval counts whatever commit it names.
func TestEvaluateBindingIgnoredWithoutDismissal(t *testing.T) {
	t.Parallel()
	pr := PR{Number: 1, HeadSHA: "head", Author: "author", RepoPrivate: true}
	plain := []Approval{{Source: SourcePRComment, Approver: "reviewer", SubmittedAt: time.Now()}}
	rules := Rules{RequiredApprovals: 1, Binding: BindingStrictSHA}
	if res := Evaluate(rules, plain, pr, nil, pr.Author, time.Now()); !res.Satisfied {
		t.Fatalf("a plain approve must count when dismiss_on_new_commit is off; trace=%v", res.Trace)
	}
}
