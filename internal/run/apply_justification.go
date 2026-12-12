package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/reeveops/reeve/internal/core/breakglass"
	"github.com/reeveops/reeve/internal/core/redact"
	"github.com/reeveops/reeve/internal/core/render"
)

// resolveJustificationPolicy merges shared.yaml with the per-run flag
// overrides carried on the request.
func resolveJustificationPolicy(in ApplyInput) breakglass.JustificationPolicy {
	p := toJustificationPolicy(in.Shared)
	if in.BreakGlass.MinLength != nil {
		p.MinLength = *in.BreakGlass.MinLength
	}
	if in.BreakGlass.Banned != nil {
		p.Banned = in.BreakGlass.Banned
	}
	return p
}

// checkBreakGlassJustification applies the justification policy. A refusal
// fails closed and writes the same short line to the CI log and the PR
// comment, both through the run's redactor. When the comment is delivered
// the returned RefusalError is marked Reported, so neither Apply's deferred
// reporter nor the command's failure reporter posts it again. When the post
// fails, Reported stays false and the deferred reporter retries the comment.
func checkBreakGlassJustification(ctx context.Context, in ApplyInput, r *redact.Redactor) error {
	policy := resolveJustificationPolicy(in)
	err := breakglass.CheckJustification(policy, in.BreakGlass.Justification)
	if err == nil {
		return nil
	}
	var jerr *breakglass.JustificationError
	if !errors.As(err, &jerr) {
		return refuseBlocked("break_glass", nextJustification, fmt.Errorf("break-glass refused: %w", err))
	}
	// Redact the phrase before Error() quotes it: %q escapes a newline to a
	// literal \n, which would hide a secret from the redactor's patterns.
	// The sanitized copy is also what any later reporter sees.
	sanitized := *jerr
	sanitized.Phrase = r.Redact(jerr.Phrase)
	jerr = &sanitized
	refused := fmt.Errorf("break-glass refused: %w", jerr)
	reason := r.Redact(jerr.Error())
	slog.Warn("break-glass refused",
		"op", "apply",
		"source", "break_glass",
		"rule", jerr.Rule,
		"min_length", jerr.MinLength,
		"length", jerr.Length,
		"banned_phrase", jerr.Phrase,
		"justification", r.Redact(in.BreakGlass.Justification),
		"actor", r.Redact(in.Actor),
		"pr", in.PRNumber,
		"reason", reason)
	delivered := false
	if in.VCS != nil {
		if cerr := in.VCS.PostComment(ctx, in.PRNumber, render.BreakGlassRefused(reason)); cerr != nil {
			slog.Warn("posting break-glass refusal comment failed; the run is still refused",
				"pr", in.PRNumber, "error", r.Redact(cerr.Error()))
		} else {
			delivered = true
		}
	}
	return &RefusalError{Source: "break_glass", Next: nextJustification, Blocked: true, Reported: delivered, Err: refused}
}

// nextJustification is the next step for a refused justification. The
// refusal reason already ends with it; the deferred reporter uses it only
// when the refusal comment could not be posted.
const nextJustification = "write a real reason, then comment `" + breakglass.Usage + "` again"
