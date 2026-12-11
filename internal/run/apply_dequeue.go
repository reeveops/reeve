package run

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/core/discovery"
	"github.com/reeveops/reeve/internal/core/preconditions"
	"github.com/reeveops/reeve/internal/core/redact"
	"github.com/reeveops/reeve/internal/core/summary"
)

// otherGateFailed reports whether a gate other than the lock denied the run.
// A run blocked only by the lock keeps its queue entry on purpose.
func otherGateFailed(gates []summary.GateTrace) bool {
	for _, g := range gates {
		if g.Outcome == "fail" && g.Gate != string(preconditions.GateLock) {
			return true
		}
	}
	return false
}

// dequeueBlockedRun removes this run's own holder or queue entry and returns
// the note for the gate-blocked comment. A removal failure is reported, redacted.
func dequeueBlockedRun(ctx context.Context, ls *blocks.Store, s discovery.Stack, pr int, runID string, ttl time.Duration, redactor *redact.Redactor) string {
	if _, err := ls.UnlockRun(ctx, s.Project, s.Name, pr, runID, ttl); err != nil {
		slog.Warn("lock queue removal failed", "stack", s.Ref(), "pr", pr, "err", err)
		return fmt.Sprintf("Could not remove this PR from the lock queue for %s (%s); re-run `/reeve apply` once the gates pass.",
			s.Ref(), redactor.Redact(err.Error()))
	}
	return fmt.Sprintf("Removed from the lock queue for %s; re-run `/reeve apply` once the gates pass.", s.Ref())
}

// appendNote keeps the primary gate error and adds note after it.
func appendNote(msg, note string) string {
	if msg == "" {
		return note
	}
	return msg + " " + note
}
