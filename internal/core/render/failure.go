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
// strings. A multi-line reason keeps only its first line: the full error is
// in the CI log.
func CommandFailure(op, reason, next string) string {
	reason = strings.TrimSpace(reason)
	if i := strings.IndexByte(reason, '\n'); i >= 0 {
		reason = strings.TrimSpace(reason[:i])
	}
	var b strings.Builder
	b.WriteString(CommandFailureMarker(op))
	b.WriteString("\n")
	fmt.Fprintf(&b, "⛔ **reeve %s failed:** %s\n", op, breakFences(reason))
	if next = strings.TrimSpace(next); next != "" {
		fmt.Fprintf(&b, "\n**Next:** %s\n", next)
	}
	return b.String()
}

// breakFences keeps text that comes from errors from opening or closing a
// code fence: triple backticks are broken with zero-width spaces.
func breakFences(s string) string {
	return strings.ReplaceAll(s, "```", "`\u200b`\u200b`")
}
