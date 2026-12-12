package run

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/approvals"
	"github.com/reeveops/reeve/internal/vcs"
	"github.com/reeveops/reeve/internal/vcs/codeowners"
)

// gateInputVCS is the VCS surface needed to gather gate inputs. Both
// applyVCS and explainVCS satisfy it.
type gateInputVCS interface {
	ChecksGreen(ctx context.Context, sha string, opts vcs.ChecksGreenOpts) (bool, []string, error)
	CompareBranches(ctx context.Context, base, head string) (int, error)
	approvals.Source
	ListCommentApprovals(ctx context.Context, pr approvals.PR, cfg vcs.CommentApprovalConfig) ([]approvals.Approval, error)
	FetchCodeowners(ctx context.Context) (string, error)
}

// prChangeFingerprinter is optional: a VCS that can fingerprint a commit's
// PR changes lets an approval on an earlier commit cover HEAD when the
// changes are identical (a base merge). Without it every approval on an
// older commit is dismissed, as before.
type prChangeFingerprinter interface {
	PRChangeFingerprint(ctx context.Context, base, head string) (string, error)
}

// gateInputs is everything the preconditions gates need that has to be read
// from the VCS, gathered once.
//
// Apply and explain must agree on these. Explain's entire job is answering
// "why is my apply blocked", which is only trustworthy if it evaluates the
// same inputs apply does - and when the two computed them separately, a new
// approval source or a changed head-SHA rule needed two edits to stay
// honest.
//
// The two callers do NOT agree on what to do when a read fails, so that
// stays with them. Apply fails closed: an API outage must never silently
// pass a gate. Explain degrades: it is a diagnostic, so a gate it could not
// evaluate is reported as such rather than killing the whole report. The
// errors whose handling differs are therefore recorded on the struct rather
// than returned; the ones both callers treat identically (approvals,
// CODEOWNERS - both fail closed) are returned directly.
type gateInputs struct {
	// ChecksErr and CompareErr are non-nil when that input could not be
	// read. The values alongside them are already set to the fail-closed
	// answer, so a caller that ignores the error still blocks.
	ChecksGreen   bool
	FailingChecks []string
	ChecksErr     error

	Behind     int
	CompareErr error

	ApprovalsCfg approvals.Config
	ApprovalPR   approvals.PR
	RawApprovals []approvals.Approval
	Codeowners   map[string][]string
}

// UpToDate reports whether the branch is level with its base.
func (g *gateInputs) UpToDate() bool { return g.Behind == 0 }

// gatherGateInputs reads the PR-level gate inputs shared by apply and
// explain. pr must already be fetched; commitSHA is the SHA under
// evaluation and changed the PR's changed-file list.
func gatherGateInputs(
	ctx context.Context,
	v gateInputVCS,
	shared *schemas.Shared,
	commentCfg vcs.CommentApprovalConfig,
	prNumber int,
	pr *vcs.PR,
	commitSHA string,
	changed []string,
	checksOpts vcs.ChecksGreenOpts,
) (*gateInputs, error) {
	g := &gateInputs{}

	g.ChecksGreen, g.FailingChecks, g.ChecksErr = v.ChecksGreen(ctx, commitSHA, checksOpts)
	// Check names and status contexts are external text that flow into gate
	// reasons, logs, and PR comments. Redact at this shared run-layer seam,
	// before any of those sinks consume them.
	if g.FailingChecks != nil {
		redactor := BuildRedactor(shared)
		redacted := make([]string, len(g.FailingChecks))
		for i, failure := range g.FailingChecks {
			redacted[i] = redactor.Redact(failure)
		}
		g.FailingChecks = redacted
	}
	if g.ChecksErr != nil {
		g.ChecksGreen = false // fail closed even if the caller ignores the error
	} else if !g.ChecksGreen {
		slog.Info("required checks not green", "failing", g.FailingChecks, "sha", commitSHA)
	}

	g.Behind, g.CompareErr = v.CompareBranches(ctx, pr.BaseRef, commitSHA)
	if g.CompareErr != nil {
		g.Behind = -1 // never reads as up-to-date
	}

	// Match approvals against pr.HeadSHA (from the VCS API) so
	// dismiss_on_new_commit compares against the real PR HEAD, not the SHA
	// the runner happened to check out - which may be a merge commit.
	approvalHeadSHA := pr.HeadSHA
	if approvalHeadSHA == "" {
		approvalHeadSHA = commitSHA
	}
	g.ApprovalsCfg = toApprovalsConfig(shared)
	g.ApprovalPR = approvals.PR{
		Number: prNumber, HeadSHA: approvalHeadSHA, Author: pr.Author, Changed: changed,
	}

	// Gather from every enabled source and union them. pr_review is on by
	// default; pr_comment is opt-in. Deduplication by approver identity
	// happens downstream in Evaluate, so someone who approves via both a
	// review and a comment still counts once.
	var reviewApprovals, commentApprovals []approvals.Approval
	var err error
	if g.ApprovalsCfg.PRReviewEnabled() {
		reviewApprovals, err = v.ListApprovals(ctx, g.ApprovalPR)
		if err != nil {
			// Fail closed: swallowing this left rawApprovals nil, so the
			// gate failed with "no approvals" instead of surfacing the
			// VCS error.
			return nil, fmt.Errorf("list approvals: %w", err)
		}
	}
	if g.ApprovalsCfg.PRCommentEnabled() {
		cfg := commentCfg
		if cfg.Command == "" {
			cfg.Command = g.ApprovalsCfg.CommentCommand()
		}
		commentApprovals, err = v.ListCommentApprovals(ctx, g.ApprovalPR, cfg)
		if err != nil {
			// Fail closed, same as pr_review: a source error blocks rather
			// than silently dropping approvals.
			return nil, fmt.Errorf("list comment approvals: %w", err)
		}
		slog.Debug("comment approvals fetched", "count", len(commentApprovals))
	}
	g.RawApprovals = approvals.MergeApprovals(reviewApprovals, commentApprovals)
	g.ApprovalPR.SameChanges = sameChangeCommits(ctx, v, pr.BaseRef, g.ApprovalPR.HeadSHA, g.RawApprovals)
	// Log the SHA approvals were actually matched against, not the one the
	// runner checked out - they differ when CI builds a merge commit, and
	// that difference is the whole point of dismiss_on_new_commit.
	slog.Debug("raw approvals fetched",
		"count", len(g.RawApprovals), "pr_head_sha", g.ApprovalPR.HeadSHA)

	// CODEOWNERS is optional: a 404 returns "" with a nil error, so only a
	// real transport error reaches here - and that must not silently pass
	// the codeowners gate.
	coContent, err := v.FetchCodeowners(ctx)
	if err != nil {
		return nil, fmt.Errorf("fetch codeowners: %w", err)
	}
	if coContent != "" {
		g.Codeowners = codeowners.Resolve(codeowners.Parse(strings.NewReader(coContent)), changed)
	}
	return g, nil
}

// sameChangeCommits returns the approved commits whose PR changes match
// HEAD's. Only full-SHA pinned approvals on older commits are checked. Any
// error or incomplete comparison leaves the commit out, which dismisses its
// approvals: a commit is kept only when the match is proven.
func sameChangeCommits(ctx context.Context, v gateInputVCS, base, head string, raw []approvals.Approval) map[string]bool {
	fp, ok := v.(prChangeFingerprinter)
	if !ok || base == "" || head == "" {
		return nil
	}
	var candidates []string
	seen := map[string]bool{}
	for _, a := range raw {
		if !a.Pinned || a.CommitSHA == head || len(a.CommitSHA) != len(head) || seen[a.CommitSHA] {
			continue
		}
		seen[a.CommitSHA] = true
		candidates = append(candidates, a.CommitSHA)
	}
	if len(candidates) == 0 {
		return nil
	}
	headFP, err := fp.PRChangeFingerprint(ctx, base, head)
	if err != nil || headFP == "" {
		slog.Warn("cannot compare PR changes at HEAD; approvals on older commits are dismissed", "head", head, "err", err)
		return nil
	}
	out := map[string]bool{}
	for _, sha := range candidates {
		got, err := fp.PRChangeFingerprint(ctx, base, sha)
		if err != nil {
			slog.Warn("cannot compare PR changes for an approved commit; its approvals are dismissed", "commit", sha, "err", err)
			continue
		}
		if got != "" && got == headFP {
			out[sha] = true
		}
	}
	return out
}

// codeownerApprovers flattens resolved CODEOWNERS into a rule whose
// approvers can be team-expanded. Without it a path owned by @org/team that
// appears in no stack approval rule never gets expanded, and the gate
// always fails.
func codeownerApprovers(resolved map[string][]string) []string {
	if len(resolved) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	for _, owners := range resolved {
		for _, o := range owners {
			seen[o] = struct{}{}
		}
	}
	out := make([]string, 0, len(seen))
	for o := range seen {
		out = append(out, o)
	}
	return out
}

// zeroChecksOptIn decides whether zero observed checks pass the
// required-checks gate. The PR head can edit preconditions.allow_zero_checks
// to turn the gate off for itself. The config value counts only when the PR
// changes no .reeve config file. The `--allow-zero-checks` flag
// comes from the workflow and always counts. listed is the length of the
// PR file list before scoping. note is non-empty when the config value was
// set and ignored.
func zeroChecksOptIn(fromConfig, fromFlag bool, changed []string, listed int) (allow bool, note string) {
	if fromFlag {
		return true, ""
	}
	if !fromConfig {
		return false, ""
	}
	if listed >= maxListedPRFiles {
		return false, fmt.Sprintf(
			"preconditions.allow_zero_checks was not used because this PR lists %d or more files, and GitHub returns at most %d. A .reeve config change can be past that limit. Split the PR, or pass --allow-zero-checks in the workflow.",
			maxListedPRFiles, maxListedPRFiles)
	}
	if edited := reeveConfigEdits(changed); len(edited) > 0 {
		return false, fmt.Sprintf(
			"preconditions.allow_zero_checks was not used because this PR changes %s. Merge the config change in its own PR first, or pass --allow-zero-checks in the workflow.",
			strings.Join(edited, ", "))
	}
	return true, ""
}

// maxListedPRFiles is the most files GitHub's PR files API returns. A list
// of this length can be cut short, so it cannot show that config is unchanged.
const maxListedPRFiles = 3000

// reeveConfigEdits returns the changed paths that are reeve config files.
// changed is relative to the reeve root, where the .reeve directory lives.
func reeveConfigEdits(changed []string) []string {
	var out []string
	for _, f := range changed {
		if strings.HasPrefix(f, ".reeve/") && (strings.HasSuffix(f, ".yaml") || strings.HasSuffix(f, ".yml")) {
			out = append(out, f)
		}
	}
	return out
}

// applyZeroChecksNote logs an ignored allow_zero_checks. When the checks
// gate failed, it puts the reason first in the failure list, so the PR
// comment names it.
func applyZeroChecksNote(gi *gateInputs, note string) {
	if note == "" {
		return
	}
	slog.Warn(note)
	// A failed checks read is the real reason. Leave it first.
	if !gi.ChecksGreen && gi.ChecksErr == nil {
		gi.FailingChecks = append([]string{note}, gi.FailingChecks...)
	}
}
