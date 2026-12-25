package render

import (
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/reeveops/reeve/internal/core/summary"
)

// BreakGlassMarker tags the break-glass section inside an apply comment so
// tooling (and humans grepping the PR) can find emergency overrides.
const BreakGlassMarker = "<!-- reeve:break-glass:v1 -->"

// BreakGlassNote is the emergency-override context rendered LOUDLY at the
// top of the apply comment. Present only for break-glass runs.
type BreakGlassNote struct {
	Actor         string
	Justification string
	AuthorizedVia string   // matched authorization source
	Overridden    []string // gates overridden (e.g. approvals, not_in_freeze)
	// ConfigModifiedInPR flags that the authorizing config/CODEOWNERS was
	// modified in this same PR (self-add is by design, but loud).
	ConfigModifiedInPR bool
}

// Apply-run progress is now reported via the accumulating timeline comment
// (see timeline.go / run.applyTimeline) rather than a one-shot "starting"
// comment, so the prior ApplyStarting renderer was removed.

// ApplyInput mirrors PreviewInput but carries apply-specific data.
type ApplyInput struct {
	RunNumber   int
	CommitSHA   string
	DurationSec int
	CIRunURL    string
	Stacks      []summary.StackSummary
	SortMode    string
	Style       string
	StackView   string // "all" (default) lists every stack; "changed" hides no-ops
	// BreakGlass, when non-nil, renders the loud emergency-override
	// section at the top of the comment.
	BreakGlass *BreakGlassNote
}

// Apply renders the apply comment markdown, guaranteed to fit GitHub's comment
// size limit. See trim.go for the ladder.
func Apply(in ApplyInput) string {
	body, _ := ApplyTrimmed(in)
	return body
}

// ApplyTrimmed renders the apply comment and reports what it dropped. Unlike a
// preview, FullPlan here is the engine's own apply output - the record of what
// happened to the infrastructure - so dropping it is named in the comment and
// must be logged by the caller.
// ApplyParts renders the apply board, paginating when overflow is enabled and
// the body does not fit. Returns nil when one comment suffices.
func ApplyParts(in ApplyInput, cfg OverflowConfig, boardMarker string) []Part {
	if !cfg.enabled() {
		return nil
	}
	note := func(omitted string) string {
		return truncationNote(PreviewInput{CIRunURL: in.CIRunURL}) + " (omitted: " + omitted + ")"
	}
	return paginate(boardRenderer{
		render: func(stacks []summary.StackSummary, o renderOpts) string {
			sub := in
			sub.Stacks = stacks
			return renderApply(sub, o)
		},
		descend: func(stacks []summary.StackSummary, o renderOpts) (string, Trim) {
			sub := in
			sub.Stacks = stacks
			return descendWithBase(
				func(oo renderOpts) string { return renderApply(sub, oo) },
				note, sortApply, sub.Stacks, sub.StackView, sub.SortMode, "full apply output", false, o,
			)
		},
		keepFullPlan: true,
		sortMode:     in.SortMode,
		view:         in.StackView,
	}, in.Stacks, cfg, boardMarker)
}

func ApplyTrimmed(in ApplyInput) (string, Trim) {
	return descend(
		func(o renderOpts) string { return renderApply(in, o) },
		func(omitted string) string {
			return truncationNote(PreviewInput{CIRunURL: in.CIRunURL}) + " (omitted: " + omitted + ")"
		},
		sortApply,
		in.Stacks, in.StackView, in.SortMode,
		"full apply output",
		false, // this is the engine's output; never drop it silently
	)
}

func renderApply(in ApplyInput, opts renderOpts) string {
	var b strings.Builder
	// Same marker preview used for this commit: under `section` the board is
	// the commit's current state, so the apply edits it rather than opening a
	// second one the reader has to find.
	b.WriteString(DashboardMarker(in.Style, in.CommitSHA))
	b.WriteString("\n")

	icon := overallIcon(in.Stacks)
	if in.BreakGlass != nil {
		icon = "🚨"
	}
	fmt.Fprintf(&b, "## %s reeve · apply · %s · [commit %s]\n\n", icon, runRef(in.RunNumber, in.CIRunURL), shortSHA(in.CommitSHA))

	if in.BreakGlass != nil {
		b.WriteString(renderBreakGlassNote(*in.BreakGlass))
	}

	n := len(in.Stacks)
	durBit := ""
	if in.DurationSec > 0 {
		durBit = fmt.Sprintf(" · ⏱ %ds", in.DurationSec)
	}
	fmt.Fprintf(&b, "**%s**%s\n\n", applyHeadline(in.Stacks), durBit)

	writePartHeader(&b, opts)

	if opts.truncationNote != "" {
		fmt.Fprintf(&b, "> ⚠️ %s\n\n", opts.truncationNote)
	}

	if n == 0 {
		// The headline already said it; a second line saying the same thing is
		// noise.
		return b.String()
	}

	if !opts.suppressTable {
		// Table: failures first.
		rows, hidden := tableRows(sortApply, opts.tableSource(in.Stacks), in.StackView, in.SortMode, opts.tableLimit)
		if opts.paginated() {
			b.WriteString("| Stack | Env | ➕ Add | 🔄 Change | ➖ Delete | 🔁 Replace | Duration | Status | Detail |\n")
			b.WriteString("|---|---|---|---|---|---|---|---|---|\n")
		} else {
			b.WriteString("| Stack | Env | ➕ Add | 🔄 Change | ➖ Delete | 🔁 Replace | Duration | Status |\n")
			b.WriteString("|---|---|---|---|---|---|---|---|\n")
		}
		for _, s := range rows {
			dur := ""
			if s.DurationMS > 0 {
				dur = fmt.Sprintf("%ds", s.DurationMS/1000)
			}
			if opts.paginated() {
				fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s | %s |\n",
					s.Ref(), envOrDash(s.Env), s.Counts.Add, s.Counts.Change, s.Counts.Delete,
					s.Counts.Replace, dur, applyStatusCell(s), partCell(opts, s.Ref()))
			} else {
				fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %s |\n",
					s.Ref(), envOrDash(s.Env), s.Counts.Add, s.Counts.Change, s.Counts.Delete,
					s.Counts.Replace, dur, applyStatusCell(s))
			}
		}
		columns := 8
		if opts.paginated() {
			columns++
		}
		writeHiddenRowNote(&b, hidden, columns)
		b.WriteString("\n")
	}

	// Per-stack details, failures first.
	dropped := 0
	for _, s := range sortApply(tableStacks(in.Stacks, StackViewAll), in.SortMode) {
		if s.Status == summary.StatusNoOp {
			continue
		}
		if !opts.sectionRendered(s.Ref()) {
			dropped++
			continue
		}
		b.WriteString("---\n\n")
		fmt.Fprintf(&b, "### %s · %s · %s\n\n", s.Ref(), envOrDash(s.Env), applyStatusCell(s))
		if s.Status == summary.StatusBlocked && len(s.Gates) > 0 {
			for _, g := range s.Gates {
				if g.Outcome == "fail" {
					fmt.Fprintf(&b, "**Blocked:** %s (`%s`)\n\n", g.Reason, g.Gate)
					break
				}
			}
		}
		shown := opts.clampError(s.Error)
		writeError(&b, shown)
		writeNext(&b, s.Next, shown)
		if s.PlanSummary != "" && opts.includeSummary {
			fmt.Fprintf(&b, "<details><summary>Summary (%d add, %d change, %d delete, %d replace)</summary>\n\n%s\n\n</details>\n\n",
				s.Counts.Add, s.Counts.Change, s.Counts.Delete, s.Counts.Replace,
				s.PlanSummary)
		}
		if s.FullPlan != "" && opts.includeFullPlan {
			b.WriteString("<details><summary>Full apply output</summary>\n\n```\n")
			b.WriteString(s.FullPlan)
			if !strings.HasSuffix(s.FullPlan, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("```\n\n</details>\n\n")
		}
	}
	writeDroppedSectionNote(&b, dropped)

	return b.String()
}

// renderBreakGlassNote emits the loud override section: its own marker, a
// GitHub warning admonition, the actor/source/overridden-gates line, the
// same-PR-config flag when set, and the justification as a quote.
func renderBreakGlassNote(n BreakGlassNote) string {
	var b strings.Builder
	b.WriteString(BreakGlassMarker + "\n")
	b.WriteString("> [!WARNING]\n")
	b.WriteString("> ### 🚨 BREAK-GLASS APPLY — emergency override\n")
	b.WriteString("> This run was forced past reeve's normal gates. Review it after the fire is out.\n")
	b.WriteString(">\n")
	fmt.Fprintf(&b, "> **Actor:** @%s · **Authorized via:** `%s`", strings.TrimPrefix(n.Actor, "@"), n.AuthorizedVia)
	if len(n.Overridden) > 0 {
		gates := make([]string, 0, len(n.Overridden))
		for _, g := range n.Overridden {
			gates = append(gates, "`"+g+"`")
		}
		fmt.Fprintf(&b, " · **Overridden gates:** %s", strings.Join(gates, ", "))
	} else {
		b.WriteString(" · **Overridden gates:** none (all gates would have passed)")
	}
	b.WriteString("\n")
	if n.ConfigModifiedInPR {
		b.WriteString(">\n> ⚠️ **The break-glass config or CODEOWNERS was modified in this same PR.** The config is read from this PR. CODEOWNERS is read from the default branch, so a CODEOWNERS edit here grants nothing until merge. Verify the change was legitimate.\n")
	}
	b.WriteString(">\n> **Justification:**\n")
	for _, line := range strings.Split(strings.TrimSpace(clampJustification(n.Justification)), "\n") {
		fmt.Fprintf(&b, "> > %s\n", line)
	}
	b.WriteString("\n")
	return b.String()
}

const breakGlassJustificationBudget = 4_000

func clampJustification(msg string) string {
	if len(msg) <= breakGlassJustificationBudget {
		return msg
	}
	const note = "\n… justification truncated; see the run log."
	cut := breakGlassJustificationBudget - len(note)
	if cut < 0 {
		cut = 0
	}
	for cut > 0 && !utf8.RuneStart(msg[cut]) {
		cut--
	}
	return msg[:cut] + note
}

// applyHeadline states what actually happened, per outcome. Counting every
// stack as "applied" - the previous behavior - read as "24 stacks applied" on a
// run where all 24 were blocked by a gate and nothing was touched.
func applyHeadline(stacks []summary.StackSummary) string {
	var applied, failed, blocked, noop int
	for _, s := range stacks {
		switch s.Status {
		case summary.StatusError:
			failed++
		case summary.StatusBlocked:
			blocked++
		case summary.StatusNoOp:
			noop++
		default:
			applied++
		}
	}
	if len(stacks) == 0 {
		return "No stacks applied"
	}
	// Lead with the outcome that most needs the reader's attention, and name
	// every non-zero group so no stack is silently folded into another's count.
	parts := make([]string, 0, 4)
	add := func(n int, label string) {
		if n > 0 {
			parts = append(parts, fmt.Sprintf("%d %s %s", n, pluralStacks(n), label))
		}
	}
	add(failed, "failed")
	add(blocked, "blocked")
	add(applied, "applied")
	add(noop, "unchanged")
	return strings.Join(parts, " · ")
}

func pluralStacks(n int) string {
	if n == 1 {
		return "stack"
	}
	return "stacks"
}

func applyStatusCell(s summary.StackSummary) string {
	switch s.Status {
	case summary.StatusError:
		return "🔴 failed"
	case summary.StatusNoOp:
		return "· no-op"
	case summary.StatusBlocked:
		if s.BlockedBy > 0 {
			return fmt.Sprintf("🔒 blocked by #%d", s.BlockedBy)
		}
		return "🔒 blocked"
	case summary.StatusPlanned:
		return "✅ applied"
	}
	return string(s.Status)
}

// sortApply surfaces failures first, then applied, then blocked, then no-op.
func sortApply(ss []summary.StackSummary, mode string) []summary.StackSummary {
	out := make([]summary.StackSummary, len(ss))
	copy(out, ss)
	if mode == "alphabetical" {
		sort.Slice(out, func(i, j int) bool { return out[i].Ref() < out[j].Ref() })
		return out
	}
	rank := map[summary.Status]int{
		summary.StatusError:   0,
		summary.StatusBlocked: 1,
		summary.StatusPlanned: 2,
		summary.StatusNoOp:    3,
	}
	sort.SliceStable(out, func(i, j int) bool {
		if rank[out[i].Status] != rank[out[j].Status] {
			return rank[out[i].Status] < rank[out[j].Status]
		}
		return out[i].Ref() < out[j].Ref()
	})
	return out
}

// BreakGlassRefusedMarker tags the comment posted when a break-glass
// justification is refused before any run starts.
const BreakGlassRefusedMarker = "<!-- reeve:break-glass-refused:v1 -->"

// BreakGlassRefused renders the one-line PR comment for a refused
// break-glass justification. reason is the already-redacted line the CI
// log also carries (breakglass.JustificationError.Error()).
func BreakGlassRefused(reason string) string {
	return BreakGlassRefusedMarker + "\n⛔ **Break-glass refused:** " + reason + "\n"
}
