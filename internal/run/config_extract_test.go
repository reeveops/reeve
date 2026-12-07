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

func TestApprovalBindingResolvesPerStack(t *testing.T) {
	t.Parallel()
	s := &schemas.Shared{}
	s.Approvals.Default.ApprovalBinding = "sha"
	s.Approvals.Stacks = map[string]schemas.ApprovalRuleYAML{
		"*/prod": {ApprovalBinding: "strict_sha"},
	}
	cfg := toApprovalsConfig(s)
	if got := approvals.Resolve(cfg, "api/dev").Binding; got != approvals.BindingSHA {
		t.Fatalf("api/dev binding = %q, want sha", got)
	}
	if got := approvals.Resolve(cfg, "api/prod").Binding; got != approvals.BindingStrictSHA {
		t.Fatalf("api/prod binding = %q, want strict_sha", got)
	}
}

// A plain approve runs through config extraction, rule resolution and the
// gate after a later push. HEAD has moved past the commit the reviewer saw;
// the comment carries no SHA, so only the binding decides whether it counts.
func TestPlainCommentApprovalAfterNewCommit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		binding string
		private bool
		want    bool
		trace   string
	}{
		{"private repo, default", "", true, true, ""},
		{"private repo, sha", "sha", true, false, "this rule sets approval_binding: sha"},
		{"public repo, default", "", false, false, "public repositories default to approval_binding: sha"},
		{"public repo, explicit standard", "standard", false, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &schemas.Shared{}
			s.Approvals.Default.RequiredApprovals = ptrInt(1)
			s.Approvals.Default.Approvers = []string{"bob"} // public repos ignore unlisted approvers
			s.Approvals.Default.ApprovalBinding = tt.binding
			rules := approvals.Resolve(toApprovalsConfig(s), "api/prod")
			pr := approvals.PR{Number: 7, HeadSHA: "pushed-after-approval", Author: "alice", RepoPrivate: tt.private}
			plain := []approvals.Approval{{Source: approvals.SourcePRComment, Approver: "bob", SubmittedAt: time.Now()}}
			res := approvals.Evaluate(rules, plain, pr, nil, pr.Author, time.Now())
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
