package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/auth"
	"github.com/reeveops/reeve/internal/blob/filesystem"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/preconditions"
	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/core/summary"
)

// captureRecords runs fn with the default logger writing JSON at Debug and
// returns every record. Tests using it change the process-wide logger, so
// they do not call t.Parallel.
func captureRecords(t *testing.T, fn func()) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(prev)
	fn()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

// findRecord returns the first record with msg.
func findRecord(t *testing.T, recs []map[string]any, msg string) map[string]any {
	t.Helper()
	for _, r := range recs {
		if r["msg"] == msg {
			return r
		}
	}
	t.Fatalf("no %q log record in %v", msg, recs)
	return nil
}

// A gate-blocked stack writes an Info log line and a PR comment line with
// the same gate, reason, and next step. Before, the block was logged only at
// Debug, so a normal CI log did not say why the apply was held back.
func TestApplyGateBlockWritesLogAndComment(t *testing.T) {
	engine, fv := trigFixture()
	fv.approvalsList = nil // approvals gate fails
	store, _ := filesystem.New(t.TempDir())
	in := trigApplyInput(t, engine, fv, "comment", "comment", store)

	var out *ApplyOutput
	var err error
	recs := captureRecords(t, func() { out, err = Apply(context.Background(), in) })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked {
		t.Fatalf("approvals gate must block: %+v", out.Stacks)
	}

	rec := findRecord(t, recs, "apply blocked")
	if rec["level"] != "INFO" {
		t.Errorf("gate block level = %v, want INFO", rec["level"])
	}
	next := preconditions.NextStep(preconditions.GateApprovals)
	want := map[string]any{
		"op": "apply", "stack": "api/prod", "pr": float64(21), "actor": "alice",
		"source": "approvals", "reason": "approvals not satisfied", "next": next,
	}
	for k, v := range want {
		if rec[k] != v {
			t.Errorf("log %s = %v, want %v", k, rec[k], v)
		}
	}

	if got := out.Stacks[0].Next; got != next {
		t.Errorf("summary next = %q, want %q", got, next)
	}
	comments := fv.allComments()
	for _, s := range []string{"approvals not satisfied", "**Next:** " + next} {
		if !strings.Contains(comments, s) {
			t.Errorf("PR comment missing %q:\n%s", s, comments)
		}
	}
}

// A state-auth failure used to set the comment's error and write no log
// line at all. It now writes both, with the same reason and next step.
func TestApplyStateAuthFailureWritesLogAndComment(t *testing.T) {
	engine, fv := trigFixture()
	store, _ := filesystem.New(t.TempDir())
	in := trigApplyInput(t, engine, fv, "comment", "comment", store)
	in.Config.Engine.State = schemas.EngineState{AuthProvider: "missing"}
	in.AuthRegistry = auth.NewRegistry() // "missing" is not registered

	var out *ApplyOutput
	var err error
	recs := captureRecords(t, func() { out, err = Apply(context.Background(), in) })
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Failed || len(engine.applied) != 0 {
		t.Fatalf("state-auth failure must fail without applying: %+v applied=%v", out, engine.applied)
	}
	rec := findRecord(t, recs, "apply failed")
	if rec["source"] != sourceStateAuth || rec["next"] != nextStateAuth || rec["stack"] != "api/prod" {
		t.Errorf("log = %v", rec)
	}
	reason, _ := rec["reason"].(string)
	if !strings.Contains(reason, "missing") {
		t.Errorf("log reason %q does not name the provider", reason)
	}
	comments := fv.allComments()
	for _, s := range []string{reason, "**Next:** " + nextStateAuth} {
		if !strings.Contains(comments, s) {
			t.Errorf("PR comment missing %q:\n%s", s, comments)
		}
	}
}

// A blocked stack whose error carries a note (the lock-queue removal) still
// logs the gate reason as the reason, with the note as detail.
func TestReportStackBlockedKeepsGateReason(t *testing.T) {
	red := BuildRedactor(nil)
	ss := summary.StackSummary{
		Project: "api", Stack: "prod", Status: summary.StatusBlocked,
		Error: "Removed from the lock queue for api/prod; re-run `/reeve apply` once the gates pass.",
		Gates: []summary.GateTrace{{Gate: "approvals", Outcome: "fail", Reason: "approvals not satisfied"}},
	}
	recs := captureRecords(t, func() { reportStack("apply", ss, 7, "", red) })
	rec := findRecord(t, recs, "apply blocked")
	if rec["reason"] != "approvals not satisfied" {
		t.Errorf("reason = %v, want the gate reason", rec["reason"])
	}
	if d, _ := rec["detail"].(string); !strings.Contains(d, "Removed from the lock queue") {
		t.Errorf("detail = %v, want the queue note", rec["detail"])
	}
}

// Every per-stack failure source writes the same redacted reason and next
// step to the log line and the rendered comment.
func TestReportStackBothSinks(t *testing.T) {
	const secret = "AKIAABCDEFGHIJKLMNOP"
	tests := []struct {
		name   string
		source string
		msg    string
		next   string
	}{
		{"state auth", sourceStateAuth, "resolve state credentials: denied for " + secret, nextStateAuth},
		{"stack auth", sourceAuth, "acquire creds for api/prod (apply): expired", nextAuth},
		{"lock store", sourceLockStore, "lock acquire: bucket unreachable", nextLockStore},
		{"engine", sourceEngine, "pulumi up failed\nmore output", nextEngine},
		{"cancelled", sourceCancelled, "run cancelled before this stack was applied: context canceled", nextCancelled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			red := BuildRedactor(nil)
			ss := summary.StackSummary{Project: "api", Stack: "prod", Env: "prod"}
			failStack(&ss, red, tt.source, tt.msg, tt.next)
			var got summary.StackSummary
			recs := captureRecords(t, func() { got = reportStack("apply", ss, 7, "bob", red) })

			rec := findRecord(t, recs, "apply failed")
			if rec["level"] != "ERROR" {
				t.Errorf("failure level = %v, want ERROR", rec["level"])
			}
			if rec["source"] != tt.source || rec["next"] != tt.next {
				t.Errorf("log source/next = %v/%v, want %s/%s", rec["source"], rec["next"], tt.source, tt.next)
			}
			reason, _ := rec["reason"].(string)
			if reason == "" || strings.Contains(reason, "\n") {
				t.Errorf("log reason must be one non-empty line, got %q", reason)
			}

			comment := render.Apply(render.ApplyInput{RunNumber: 1, CommitSHA: "deadbee", Stacks: []summary.StackSummary{got}})
			// The log joins a multi-line error into one line; the comment
			// keeps the lines. Every line of the log reason is in the comment.
			for _, part := range strings.Split(reason, "; ") {
				if !strings.Contains(comment, part) {
					t.Errorf("comment does not carry %q from the log reason:\n%s", part, comment)
				}
			}
			if !strings.Contains(comment, "**Next:** "+tt.next) {
				t.Errorf("comment does not carry the next step:\n%s", comment)
			}
			for _, sink := range []string{reason, comment} {
				if strings.Contains(sink, secret) {
					t.Errorf("secret leaked past the redactor: %q", sink)
				}
			}
		})
	}
}

// A run-level refusal (here: the PR head moved) writes a log line and an
// entry on the apply timeline comment, both with the next step.
func TestApplyRunRefusalWritesLogAndComment(t *testing.T) {
	engine, fv := trigFixture()
	store, _ := filesystem.New(t.TempDir())
	in := trigApplyInput(t, engine, fv, "comment", "comment", store)
	in.ExpectedHeadSHA = strings.Repeat("e", 40) // differs from the live head

	var err error
	recs := captureRecords(t, func() { _, err = Apply(context.Background(), in) })
	if !errors.Is(err, ErrPRHeadMismatch) {
		t.Fatalf("err = %v, want ErrPRHeadMismatch", err)
	}
	rec := findRecord(t, recs, "apply refused")
	if rec["source"] != "pr_head" || rec["next"] != nextPRHead {
		t.Errorf("log source/next = %v/%v", rec["source"], rec["next"])
	}
	comments := fv.allComments()
	if !strings.Contains(comments, "apply refused") || !strings.Contains(comments, "next: "+nextPRHead) {
		t.Errorf("timeline comment missing the refusal and next step:\n%s", comments)
	}
	if len(engine.applied) != 0 {
		t.Fatalf("refused run applied stacks: %v", engine.applied)
	}
}

// A refusal that already wrote both sinks is not reported again.
func TestReportApplyRefusalSkipsReported(t *testing.T) {
	_, fv := trigFixture()
	in := ApplyInput{PRNumber: 21, VCS: fv}
	err := &RefusalError{Source: "break_glass", Reported: true, Err: errors.New("refused")}
	recs := captureRecords(t, func() {
		reportApplyRefusal(context.Background(), in, "run-1", BuildRedactor(nil), nil, false, err)
	})
	if len(recs) != 0 || fv.allComments() != "" {
		t.Fatalf("reported refusal written again: logs=%v comments=%q", recs, fv.allComments())
	}
	if !AlreadyReported(err) {
		t.Fatal("AlreadyReported = false for a Reported refusal")
	}
	if AlreadyReported(errors.New("plain")) {
		t.Fatal("AlreadyReported = true for a plain error")
	}
}

// Every gate has its own next step; none falls through to the generic one.
func TestNextStepCoversEveryGate(t *testing.T) {
	t.Parallel()
	generic := preconditions.NextStep("")
	for _, g := range preconditions.GateOrder {
		if got := preconditions.NextStep(g); got == "" || got == generic {
			t.Errorf("gate %s has no specific next step", g)
		}
	}
}

// A multi-line error (a YAML type error names the line and the problem on
// its second line) keeps every line in the log reason.
func TestShortReasonKeepsAllLines(t *testing.T) {
	t.Parallel()
	got := shortReason(BuildRedactor(nil),
		"shared.yaml: yaml: unmarshal errors:\n  line 6: cannot unmarshal !!str `x` into int")
	if !strings.Contains(got, "line 6: cannot unmarshal") || strings.Contains(got, "\n") {
		t.Fatalf("reason = %q, want both lines on one line", got)
	}
}

// A malformed expected head gets its own next step: waiting for a new
// preview cannot fix a SHA the workflow supplied.
func TestApplyInvalidExpectedHeadNextStep(t *testing.T) {
	engine, fv := trigFixture()
	store, _ := filesystem.New(t.TempDir())
	in := trigApplyInput(t, engine, fv, "comment", "comment", store)
	in.ExpectedHeadSHA = "abc"

	var err error
	recs := captureRecords(t, func() { _, err = Apply(context.Background(), in) })
	if !errors.Is(err, ErrExpectedPRHeadInvalid) {
		t.Fatalf("err = %v, want ErrExpectedPRHeadInvalid", err)
	}
	rec := findRecord(t, recs, "apply refused")
	if rec["source"] != "expected_head" || rec["next"] != NextExpectedHeadInvalid {
		t.Errorf("log source/next = %v/%v", rec["source"], rec["next"])
	}
}

// timeline.add reports whether the comment was written, so a refusal whose
// own entry failed to post is still reported by the deferred handler.
func TestTimelineAddReportsDelivery(t *testing.T) {
	t.Parallel()
	sha := strings.Repeat("a", 40)
	ok := newApplyTimeline(&boardVCS{}, nil, 7, "run-1", 1, sha, "")
	if !ok.add(context.Background(), "⛔", "refused", "x") {
		t.Error("add = false for a delivered comment")
	}
	marker := render.ApplyTimelineMarker(shortSHA(sha))
	failing := newApplyTimeline(&boardVCS{upsertErr: map[string]error{marker: errors.New("boom")}}, nil, 7, "run-1", 1, sha, "")
	if failing.add(context.Background(), "⛔", "refused", "x") {
		t.Error("add = true for a failed comment write")
	}
}
