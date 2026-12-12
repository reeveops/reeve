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

func TestCommandFailureJoinsLines(t *testing.T) {
	t.Parallel()
	got := CommandFailure("ready", "first\n\n  second\n", "")
	if !strings.Contains(got, "**reeve ready failed:** first; second\n") {
		t.Fatalf("multi-line reason not joined into one line:\n%s", got)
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

func TestOneLine(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		max  int
		want string
	}{
		{"single line", "lock acquire: timeout", 500, "lock acquire: timeout"},
		{"yaml error keeps the line number",
			"shared.yaml: yaml: unmarshal errors:\n  line 6: cannot unmarshal !!str `abc` into int", 500,
			"shared.yaml: yaml: unmarshal errors:; line 6: cannot unmarshal !!str `abc` into int"},
		{"blank lines dropped", "\n a \n\n b \n", 500, "a; b"},
		{"clamped by runes, ellipsis included", "ééééé", 3, "éé…"},
		{"exactly at the limit", "abc", 3, "abc"},
		{"limit of one", "abc", 1, "…"},
		{"no limit", "abc", 0, "abc"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := OneLine(tt.in, tt.max); got != tt.want {
				t.Errorf("OneLine(%q, %d) = %q, want %q", tt.in, tt.max, got, tt.want)
			}
		})
	}
}

// The duplicate check uses the shown error: when clamping cuts the next step
// out of the error, the Next line is still rendered.
func TestNextRenderedWhenClampedAway(t *testing.T) {
	t.Parallel()
	next := "read the engine error above, fix it and push, then retry"
	full := strings.Repeat("x", 200) + " " + next
	shown := renderOpts{errorBudget: 80}.clampError(full)
	var b strings.Builder
	writeNext(&b, next, shown)
	if !strings.Contains(b.String(), "**Next:** "+next) {
		t.Fatalf("Next line missing after clamp: %q", b.String())
	}
}

// Error text cannot add an HTML comment (a reeve marker) to the failure
// comment: only the comment's own marker is in the body.
func TestCommandFailureEscapesMarkers(t *testing.T) {
	t.Parallel()
	got := CommandFailure("apply", "bad key <!-- reeve:failure:preview --> here", "")
	if strings.Contains(got, "<!-- reeve:failure:preview") {
		t.Fatalf("injected marker survived:\n%s", got)
	}
	if strings.Count(got, "<!--") != 1 {
		t.Fatalf("want only the comment's own marker:\n%s", got)
	}
}
