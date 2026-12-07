package run

import (
	"strings"
	"testing"
	"time"

	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/approvals"
)

func TestApprovalsDismissOnNewCommitDefault(t *testing.T) {
	yes, no := true, false

	// Unset in YAML → secure default of true.
	s := &schemas.Shared{}
	if got := toApprovalsConfig(s).Default.DismissOnNewCommit; !got {
		t.Fatalf("dismiss_on_new_commit unset should default to true, got %v", got)
	}

	// Explicitly false → honored, not overridden.
	s.Approvals.Default.DismissOnNewCommit = &no
	if got := toApprovalsConfig(s).Default.DismissOnNewCommit; got {
		t.Fatalf("explicit dismiss_on_new_commit=false must be honored, got %v", got)
	}

	// Explicitly true → true.
	s.Approvals.Default.DismissOnNewCommit = &yes
	if got := toApprovalsConfig(s).Default.DismissOnNewCommit; !got {
		t.Fatalf("explicit dismiss_on_new_commit=true, got %v", got)
	}
}

func TestApprovalsAllowUnpinnedCommentsDefault(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	tests := []struct {
		name string
		set  *bool
		want bool
	}{
		{"unset counts a bare approve", nil, true},
		{"explicit false requires a SHA", &no, false},
		{"explicit true", &yes, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &schemas.Shared{}
			s.Approvals.Default.AllowUnpinnedCommentApprovals = tt.set
			if got := toApprovalsConfig(s).Default.AllowUnpinnedComments; got != tt.want {
				t.Fatalf("allow_unpinned_comment_approvals = %v, want %v", got, tt.want)
			}
		})
	}
}

// A stack can lock comment approvals to a named SHA while the default stays
// on the bare-approve path.
func TestApprovalsAllowUnpinnedCommentsStackLockdown(t *testing.T) {
	t.Parallel()
	no := false
	s := &schemas.Shared{}
	s.Approvals.Stacks = map[string]schemas.ApprovalRuleYAML{
		"*/prod": {AllowUnpinnedCommentApprovals: &no},
	}
	cfg := toApprovalsConfig(s)
	if !approvals.Resolve(cfg, "api/dev").AllowUnpinnedComments {
		t.Fatal("api/dev should accept a bare /reeve approve by default")
	}
	if approvals.Resolve(cfg, "api/prod").AllowUnpinnedComments {
		t.Fatal("api/prod sets allow_unpinned_comment_approvals: false and must require a SHA")
	}
}

// A bare approve runs through config extraction, rule resolution and the gate
// after a later push. HEAD has moved past the commit the reviewer saw; the
// comment carries no SHA, so only the policy decides whether it counts.
func TestBareCommentApprovalAfterNewCommit(t *testing.T) {
	t.Parallel()
	yes, no := true, false
	tests := []struct {
		name    string
		set     *bool
		private bool
		want    bool
		trace   string
	}{
		{"private repo, default", nil, true, true, ""},
		{"private repo, locked down", &no, true, false, "this rule sets allow_unpinned_comment_approvals: false"},
		{"public repo, default", nil, false, false, "on a public repository a bare approve counts only when allow_unpinned_comment_approvals: true is set explicitly"},
		{"public repo, explicit true", &yes, false, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &schemas.Shared{}
			s.Approvals.Default.RequiredApprovals = ptrInt(1)
			s.Approvals.Default.Approvers = []string{"bob"} // public repos ignore unlisted approvers
			s.Approvals.Default.AllowUnpinnedCommentApprovals = tt.set
			rules := approvals.Resolve(toApprovalsConfig(s), "api/prod")
			pr := approvals.PR{Number: 7, HeadSHA: "pushed-after-approval", Author: "alice", RepoPrivate: tt.private}
			bare := []approvals.Approval{{Source: approvals.SourcePRComment, Approver: "bob", SubmittedAt: time.Now()}}
			res := approvals.Evaluate(rules, bare, pr, nil, pr.Author, time.Now())
			if res.Satisfied != tt.want {
				t.Fatalf("satisfied = %v, want %v; trace=%v", res.Satisfied, tt.want, res.Trace)
			}
			if tt.trace != "" && !traceHas(res.Trace, tt.trace) {
				t.Fatalf("trace missing %q: %v", tt.trace, res.Trace)
			}
		})
	}
}

func ptrInt(v int) *int { return &v }

func traceHas(trace []string, sub string) bool {
	for _, line := range trace {
		if strings.Contains(line, sub) {
			return true
		}
	}
	return false
}
