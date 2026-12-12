package render

import (
	"fmt"
	"strings"
)

// CommandFailureMarker tags the one comment a PR-triggered command keeps
// for its latest failure. One marker per command, so a retried failure
// edits the comment instead of posting a new one.
func CommandFailureMarker(op string) string {
	return fmt.Sprintf("<!-- reeve:failure:%s -->", op)
}

// CommandFailure renders the PR comment for a command that stopped before
// it could post its normal result: what failed, why, and the one next step.
// reason and next must already be redacted; the CI log carries the same two
// strings. A multi-line reason is joined into one line (see OneLine).
func CommandFailure(op, reason, next string) string {
	reason = escapeMarkup(OneLine(reason, MaxReasonLen))
	var b strings.Builder
	b.WriteString(CommandFailureMarker(op))
	b.WriteString("\n")
	fmt.Fprintf(&b, "⛔ **reeve %s failed:** %s\n", op, breakFences(reason))
	if next = strings.TrimSpace(next); next != "" {
		fmt.Fprintf(&b, "\n**Next:** %s\n", next)
	}
	return b.String()
}

// MaxReasonLen bounds a refusal reason in a log line and a failure comment.
// It fits a typical multi-line error, such as a YAML error with its line
// number, in full.
const MaxReasonLen = 500

// OneLine joins every non-empty line of s with "; " and clamps the result to
// max runes, the "…" included (max <= 0 means no limit), so a multi-line error keeps the lines that say what to fix
// (a YAML error names the line and the problem on its second line). s must
// already be redacted.
func OneLine(s string, max int) string {
	var parts []string
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			parts = append(parts, line)
		}
	}
	out := strings.Join(parts, "; ")
	if r := []rune(out); max > 0 && len(r) > max {
		out = string(r[:max-1]) + "…"
	}
	return out
}

// escapeMarkup stops error text from carrying HTML into the comment. The
// reason can quote a fork PR's own config; an HTML comment in it would add a
// reeve marker that a later upsert for that marker would edit.
func escapeMarkup(s string) string {
	return strings.ReplaceAll(s, "<", "&lt;")
}

// breakFences keeps text that comes from errors from opening or closing a
// code fence: triple backticks are broken with zero-width spaces.
func breakFences(s string) string {
	return strings.ReplaceAll(s, "```", "`\u200b`\u200b`")
}
