package run

import (
	"testing"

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
