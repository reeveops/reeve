package render

import (
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/core/summary"
)

func TestCommandFailureGolden(t *testing.T) {
	t.Parallel()
	got := CommandFailure("apply", "load config: .reeve/shared.yaml: unknown key \"bucket.nme\"\nmore detail",
		"fix the config error above (`reeve lint` checks it) and push")
	assertGolden(t, "command_failure.md", got)
}

func TestCommandFailureKeepsOneLine(t *testing.T) {
	t.Parallel()
	got := CommandFailure("ready", "first\nsecond", "")
	if strings.Contains(got, "second") {
		t.Fatalf("multi-line reason leaked past the first line:\n%s", got)
	}
	if strings.Contains(got, "**Next:**") {
		t.Fatalf("empty next step rendered a Next line:\n%s", got)
	}
	if !strings.HasPrefix(got, CommandFailureMarker("ready")) {
		t.Fatalf("missing per-command marker:\n%s", got)
	}
}

// A blocked or failed stack shows its one next step under the reason, in
// the apply comment and in the preview comment.
func TestApplyGolden_NextSteps(t *testing.T) {
	t.Parallel()
	in := ApplyInput{
		RunNumber: 12, CommitSHA: "deadbee",
		Stacks: []summary.StackSummary{
			{
				Project: "api", Stack: "prod", Env: "prod",
				Status: summary.StatusBlocked,
				Gates: []summary.GateTrace{
					{Gate: "approvals", Outcome: "fail", Reason: "approvals not satisfied"},
				},
				Next: "get the required approvals (`/reeve explain` lists them), then comment `/reeve apply`",
			},
			{
				Project: "db", Stack: "prod", Env: "prod",
				Status: summary.StatusError,
				Error:  "resolve state credentials: aws_oidc: AssumeRoleWithWebIdentity: AccessDenied",
				Next:   "check the state backend credentials in .reeve/auth.yaml (`reeve lint` validates them), then retry",
			},
		},
	}
	assertGolden(t, "apply_next_steps.md", Apply(in))
}

func TestPreviewGolden_NextStep(t *testing.T) {
	t.Parallel()
	in := PreviewInput{
		Op: "preview", RunNumber: 9, CommitSHA: "deadbee",
		Stacks: []summary.StackSummary{
			{
				Project: "api", Stack: "prod", Env: "prod",
				Status: summary.StatusError,
				Error:  "pulumi preview failed: snake oil",
				Next:   "fix the error and push, or comment `/reeve preview` to retry",
			},
		},
	}
	assertGolden(t, "preview_error_next.md", Preview(in))
}

// A next step the error already states is not repeated on its own line.
func TestNextNotRepeatedWhenInError(t *testing.T) {
	t.Parallel()
	next := "Run `/reeve preview` to see the current state before re-applying."
	got := Apply(ApplyInput{RunNumber: 1, CommitSHA: "deadbee", Stacks: []summary.StackSummary{{
		Project: "api", Stack: "prod", Env: "prod", Status: summary.StatusError,
		Error: "Apply aborted on api/prod: lock lost. " + next,
		Next:  next,
	}}})
	if strings.Contains(got, "**Next:**") {
		t.Fatalf("next step repeated:\n%s", got)
	}
	if !strings.Contains(got, next) {
		t.Fatalf("next step missing:\n%s", got)
	}
}
