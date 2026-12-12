package run

import (
	"context"
	"errors"
	"log/slog"

	"github.com/reeveops/reeve/internal/core/preconditions"
	"github.com/reeveops/reeve/internal/core/redact"
	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/core/summary"
)

// Every refusal or failure reeve reports writes the same short reason and
// next step to two sinks: the CI log (a structured slog line) and the PR
// comment. The helpers below derive both from one value, so the two sinks
// cannot drift apart.

// Default next steps for per-stack failures that are not gate blocks.
const (
	nextLockStore = "check the lock bucket is reachable with the configured credentials, then retry"
	nextStateAuth = "check the state backend credentials in .reeve/auth.yaml (`reeve lint` validates them), then retry"
	nextAuth      = "check this stack's credential binding in .reeve/auth.yaml (`reeve lint` validates it), then retry"
	nextEngine    = "read the engine error above, fix it and push, then retry"
	nextCancelled = "re-run the workflow. Stacks after the cancellation did not run."
	// The lock messages below are sentences in the error text itself, so
	// the comment does not repeat them on a separate Next line.
	nextSamePR          = "wait for it to finish, then re-run `/reeve apply`. This PR keeps the lock."
	nextLockLostBefore  = "Run `/reeve preview` and re-run `/reeve apply`."
	nextLockLostDuring  = "Run `/reeve preview` to see the current state before re-applying."
	nextHoldNotSecured  = "Re-run `/reeve apply` once the lock store answers again."
	nextRefreshLockLost = "Run `/reeve preview` to see the current state."
	nextEngineHeld      = "fix the change and run `/reeve apply` again. This PR keeps the lock until an apply succeeds or it is unlocked."

	nextPreviewEngine = "fix the error and push, or comment `/reeve preview` to retry"
)

// Next steps for run-level refusals.
const (
	nextApplyDefault = "fix the error above, then comment `/reeve apply` again"
	nextVCS          = "GitHub could not be read, so the gates fail closed. Check the token's permissions, then comment `/reeve apply` again."
	nextDiscovery    = "run `reeve stacks` locally to see the discovery error, fix it and push"
	// NextExpectedHeadInvalid is the next step for a malformed
	// REEVE_EXPECTED_HEAD_SHA: waiting for a new preview cannot fix it.
	NextExpectedHeadInvalid = "set REEVE_EXPECTED_HEAD_SHA in the workflow to the full 40-character lowercase SHA it checked out, then retry"
	nextPRHead              = "the PR head moved during the run. Wait for the preview of the new commit, then comment `/reeve apply`."
	nextPreviewHistory      = "follow docs/operations.md#preview-history-recovery, or push a new commit"
	nextBreakGlassConfig    = "configure break_glass in .reeve/shared.yaml (see docs/break-glass.md), or use the normal approval path"
	nextBreakGlassDenied    = "ask an actor listed in break_glass to run it, or use the normal approval path"
	nextAudit               = "check the audit bucket is configured and writable, then retry"
	nextRunner              = "check the runner's temp directory is writable, then retry"
)

// Stack sources for summary.StackSummary.Source.
const (
	sourceCancelled = "cancelled"
	sourceLock      = "lock"
	sourceLockStore = "lock_store"
	sourceStateAuth = "state_auth"
	sourceAuth      = "auth"
	sourceEngine    = "engine"
	sourceFreeze    = "freeze"
)

// failStack marks ss failed with a redacted error, the step that failed, and
// the next step. The caller still passes it through reportStack.
func failStack(ss *summary.StackSummary, red *redact.Redactor, source, msg, next string) {
	ss.Status = summary.StatusError
	ss.Error = red.Redact(msg)
	ss.Source = source
	ss.Next = next
}

// firstFailedGate returns the first failing gate in a stack's trace.
func firstFailedGate(ss summary.StackSummary) (summary.GateTrace, bool) {
	for _, g := range ss.Gates {
		if g.Outcome == string(preconditions.OutcomeFail) {
			return g, true
		}
	}
	return summary.GateTrace{}, false
}

// reportStack fills in the next step for a blocked or failed stack and
// writes the matching CI log line. Gate blocks log at Info (the gate did its
// job); failures log at Error. Stacks that applied or planned are returned
// unchanged and not logged. The returned summary is what the PR comment
// renders, so both sinks carry the same reason and next step.
func reportStack(op string, ss summary.StackSummary, pr int, actor string, red *redact.Redactor) summary.StackSummary {
	if ss.Status != summary.StatusBlocked && ss.Status != summary.StatusError {
		return ss
	}
	reason, detail := ss.Error, ""
	if ss.Status == summary.StatusBlocked {
		if g, ok := firstFailedGate(ss); ok {
			if ss.Source == "" {
				ss.Source = g.Gate
			}
			// The gate reason is the refusal. Anything else in the error
			// (such as the lock-queue removal note) is logged as detail.
			if ss.Error != "" && ss.Error != g.Reason {
				detail = ss.Error
			}
			reason = g.Reason
			if ss.Next == "" {
				ss.Next = preconditions.NextStep(preconditions.GateID(g.Gate))
			}
		}
	}
	if ss.Next == "" {
		if ss.Status == summary.StatusBlocked {
			ss.Next = preconditions.NextStep("")
		} else {
			ss.Next = nextEngine
		}
	}
	if ss.Source == "" {
		ss.Source = "unknown"
	}
	ss.Next = red.Redact(ss.Next)
	attrs := []any{
		"op", op,
		"stack", ss.Ref(),
		"pr", pr,
		"source", ss.Source,
		"reason", shortReason(red, reason),
		"next", ss.Next,
	}
	if actor != "" {
		attrs = append(attrs, "actor", red.Redact(actor))
	}
	if detail != "" {
		attrs = append(attrs, "detail", shortReason(red, detail))
	}
	if ss.BlockedBy > 0 {
		attrs = append(attrs, "blocked_by_pr", ss.BlockedBy)
	}
	if ss.Status == summary.StatusBlocked {
		slog.Info(op+" blocked", attrs...)
	} else {
		slog.Error(op+" failed", attrs...)
	}
	return ss
}

// shortReason redacts s and joins all its lines into one, clamped for a log
// line. The per-stack PR comment keeps the full (redacted) error.
func shortReason(red *redact.Redactor, s string) string {
	return render.OneLine(red.Redact(s), render.MaxReasonLen)
}

// RefusalError is a run-level refusal: the whole run stopped before (or
// instead of) touching any stack. It keeps the cause's message unchanged and
// carries the step that refused and the one next step, so the CI log line
// and the PR comment can both say what to do.
type RefusalError struct {
	Source string
	Next   string
	// Blocked marks a deliberate policy refusal (logged at Warn) rather
	// than a failure (logged at Error). Both exit nonzero.
	Blocked bool
	// Reported means the refusing code already wrote both the CI log line
	// and the PR comment; Apply's deferred reporter then writes nothing.
	Reported bool
	// Logged means the refusing code already wrote the CI log line but not
	// the PR comment; a command reporter then posts only the comment.
	Logged bool
	Err    error
}

func (e *RefusalError) Error() string { return e.Err.Error() }
func (e *RefusalError) Unwrap() error { return e.Err }

// refuse wraps err as a RefusalError. A nil err stays nil.
func refuse(source, next string, err error) error {
	if err == nil {
		return nil
	}
	return &RefusalError{Source: source, Next: next, Err: err}
}

// refuseBlocked wraps err as a policy refusal (see RefusalError.Blocked).
func refuseBlocked(source, next string, err error) error {
	if err == nil {
		return nil
	}
	return &RefusalError{Source: source, Next: next, Blocked: true, Err: err}
}

// refusalFacts returns the source and next step for a run-level error. An
// error that is not a RefusalError gets a generic source and next step.
func refusalFacts(err error, defaultNext string) (source, next string) {
	var re *RefusalError
	if errors.As(err, &re) {
		source, next = re.Source, re.Next
	}
	if source == "" {
		source = "run"
	}
	if next == "" {
		next = defaultNext
	}
	return source, next
}

// reportApplyRefusal writes a run-level apply refusal to both sinks: one CI
// log line and one entry on the commit's apply timeline comment. It runs
// from Apply's deferred handler, so every early return is covered.
func reportApplyRefusal(ctx context.Context, in ApplyInput, runID string, red *redact.Redactor, tl *applyTimeline, commented bool, err error) {
	var re *RefusalError
	if errors.As(err, &re) && re.Reported {
		return
	}
	source, next := refusalFacts(err, nextApplyDefault)
	blocked := re != nil && re.Blocked
	var pse *previewSnapshotLoadError
	switch {
	case errors.Is(err, ErrExpectedPRHeadInvalid):
		source, next, blocked = "expected_head", NextExpectedHeadInvalid, true
	case errors.Is(err, ErrPRHeadMismatch):
		source, next, blocked = "pr_head", nextPRHead, true
	case errors.As(err, &pse):
		source, next = "preview_history", nextPreviewHistory
	}
	next = red.Redact(next)
	reason := shortReason(red, err.Error())
	attrs := []any{
		"op", "apply",
		"pr", in.PRNumber,
		"actor", red.Redact(in.Actor),
		"sha", in.CommitSHA,
		"run_id", runID,
		"source", source,
		"reason", reason,
		"next", next,
	}
	if blocked {
		slog.Warn("apply refused", attrs...)
	} else {
		slog.Error("apply failed", attrs...)
	}
	if commented {
		return
	}
	if tl == nil {
		tl = newApplyTimeline(in.VCS, in.Blob, in.PRNumber, runID, in.RunNumber, in.CommitSHA, in.CIRunURL)
	}
	pctx, end := terminalContext(ctx)
	defer end()
	label := "apply failed"
	if blocked {
		label = "apply refused"
	}
	tl.add(pctx, "⛔", label, reason+". Next: "+next)
}

// AlreadyReported reports whether err is a RefusalError whose refusing code
// already wrote both the CI log line and the PR comment. Command wrappers
// use it to avoid reporting the same refusal twice.
func AlreadyReported(err error) bool {
	var re *RefusalError
	return errors.As(err, &re) && re.Reported
}
