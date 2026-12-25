package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/reeveops/reeve/internal/audit"
	"github.com/reeveops/reeve/internal/auth"
	"github.com/reeveops/reeve/internal/blob"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/approvals"
	"github.com/reeveops/reeve/internal/core/breakglass"
	"github.com/reeveops/reeve/internal/core/discovery"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
	"github.com/reeveops/reeve/internal/core/preconditions"
	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/core/summary"
	"github.com/reeveops/reeve/internal/iac"
	"github.com/reeveops/reeve/internal/notify"
	"github.com/reeveops/reeve/internal/observability/annotations"
	reeveotel "github.com/reeveops/reeve/internal/observability/otel"
	"github.com/reeveops/reeve/internal/vcs"
)

// applyEngine is what run/apply.go needs from an IaC adapter.
type applyEngine interface {
	Engine
	iac.Applier
}

// applyVCS is the extended VCS surface for apply-time gate resolution.
type applyVCS interface {
	prReader
	commentPoster
	Capabilities() vcs.CommentCapabilities
	GetPR(ctx context.Context, number int) (*vcs.PR, error)
	// checks / up-to-date
	ChecksGreen(ctx context.Context, sha string, opts vcs.ChecksGreenOpts) (bool, []string, error)
	CompareBranches(ctx context.Context, base, head string) (int, error)
	// approvals
	approvals.Source
	// pr_comment approval source (opt-in via approvals.sources). Reads
	// historical PR comments and re-enforces the author_association gate.
	ListCommentApprovals(ctx context.Context, pr approvals.PR, cfg vcs.CommentApprovalConfig) ([]approvals.Approval, error)
	// CODEOWNERS
	FetchCodeowners(ctx context.Context) (string, error)
	// team expansion (called by core/approvals to resolve org/team rules)
	ListTeamMembers(ctx context.Context, slug string) ([]string, error)
}

// ApplyInput wires dependencies and run context.
type ApplyInput struct {
	PRNumber        int
	CommitSHA       string // best-effort; overridden from PR HEAD post-GetPR
	ExpectedHeadSHA string // immutable workload checkout supplied by the maintained action
	RunNumber       int
	RunAttempt      int
	CIRunID         int64
	CIRunURL        string
	// SelfCheckNames is the list of check_run names that belong to reeve
	// itself and must be skipped when computing ChecksGreen (otherwise a
	// previously failed apply pins the gate red on the same SHA forever).
	// Typically populated from $GITHUB_WORKFLOW + $GITHUB_JOB.
	SelfCheckNames []string
	RepoRoot       string
	RepoPath       string // RepoRoot relative to the VCS repository root.
	RepoFull       string // "owner/name" for audit log
	Actor          string
	Engine         applyEngine
	Config         *schemas.Engine
	Shared         *schemas.Shared
	AuthConfig     *schemas.Auth
	AuthRegistry   *auth.Registry
	Notifications  *schemas.Notifications
	Blob           blob.Store
	Locks          *blocks.Store
	VCS            applyVCS
	AuditWriter    *audit.Writer
	OTEL           *reeveotel.Provider
	Annotations    []annotations.Emitter
	// TriggerSource records how this apply was initiated: "comment" (a
	// /reeve apply comment) or "merge" (the PR was merged). It is compared
	// against the configured apply.trigger mode so that exactly one
	// initiation path applies; a mismatch is a deliberate no-op. Empty is
	// treated as "comment" for backward compatibility. Break-glass runs are
	// exempt (see below).
	TriggerSource string
	// Force re-applies even when this commit is already recorded as applied,
	// bypassing the already-applied guard.
	Force bool
	// Refresh reconciles engine state with live infrastructure before
	// applying (`/reeve apply --refresh`). It is incompatible with plan
	// locking by construction - a refresh can change the diff, which is the
	// one thing a locked plan forbids - so requesting it turns locking off
	// for this run and says so on the timeline.
	Refresh bool
	// AllowZeroChecks overrides the preconditions allow_zero_checks opt-out
	// from the CLI: zero observed checks pass the required-checks gate.
	// Config (shared.yaml) opts in per repository; the flag is the action's
	// equivalent knob.
	AllowZeroChecks bool
	// CommentApproval configures the opt-in pr_comment approval source
	// (approvals.sources). It carries the command prefixes and
	// author_association allowlist from the action inputs so the source can
	// re-enforce the same authorization gate action.yml uses for command
	// dispatch. Only consulted when approvals.sources enables pr_comment.
	CommentApproval vcs.CommentApprovalConfig
	// BreakGlass, when non-nil, requests an emergency apply: approvals are
	// overridden (freeze too, unless disabled in config), authorization is
	// resolved against the PR HEAD's break_glass config, and the run is
	// loudly audited. Locks and every other gate still apply.
	BreakGlass *BreakGlassRequest
}

// BreakGlassRequest carries the operator-supplied emergency context.
type BreakGlassRequest struct {
	// Justification is mandatory and must pass the justification policy;
	// it lands verbatim in the audit record and the PR comment.
	Justification string
	// MinLength, when non-nil, replaces break_glass.justification.min_length
	// for this run (--justification-min-length).
	MinLength *int
	// Banned, when non-nil, replaces break_glass.justification.banned for
	// this run (--justification-banned), already expanded from `default`.
	Banned []string
}

// ApplyOutput bundles the artifacts from an apply run.
type ApplyOutput struct {
	Stacks      []summary.StackSummary
	CommentBody string
	RunID       string
	DurationSec int
	Blocked     bool // true if any stack was blocked by preconditions
	// Failed is true when at least one stack's apply errored (lock storage,
	// auth resolution, or engine failure). Callers MUST exit nonzero on it -
	// a failed apply is never a green run. Blocked without Failed is a
	// deliberate non-failure (preconditions held the run back; exit zero).
	Failed bool
	// FailedStacks lists the "project/stack" refs with StatusError, in run
	// order, for the caller's exit-error summary line.
	FailedStacks []string
}

type previewSnapshotLoadError struct {
	cause  error
	detail string
}

func (e *previewSnapshotLoadError) Error() string {
	return "load preview snapshot: " + e.detail + "; remove the named object or push a new commit, or use authorized break-glass to recover"
}

func (e *previewSnapshotLoadError) Unwrap() error { return e.cause }

// Apply runs apply for stacks affected by the PR. For each stack:
// 1. Acquire lock (or queue).
// 2. Evaluate preconditions.
// 3. If gates pass, run engine apply.
// 4. Release lock (promotes queue).
// 5. Emit audit entry.
// The PR comment is updated at the end with the aggregated results.
func Apply(ctx context.Context, in ApplyInput) (out *ApplyOutput, retErr error) {
	start := time.Now()
	runID := runIdentity("apply", in.RunNumber, in.RunAttempt, in.CommitSHA)

	// One invocation-scoped redactor for the whole run. Every sink takes it:
	// the log handler (installed here so a log line can never output past
	// it), the PR comment, the timeline, and the audit entry. Secrets
	// registered per stack below accumulate on this instance, so a secret
	// learned for stack A masks everywhere.
	redactor, releaseRedactor := InstallInvocationRedactor(in.Shared)
	defer releaseRedactor()

	// Run-level refusals (the run stops before any stack result exists)
	// write one CI log line and one PR comment entry with the reason and
	// next step. A refusal whose own timeline entry was delivered sets
	// refusalCommented so it is not posted twice; a failed write leaves it
	// false and the deferred reporter posts on a terminal context. Deferred after the
	// redactor install, so it runs while the redactor is still installed.
	var timeline *applyTimeline
	refusalCommented := false
	defer func() {
		if retErr != nil && out == nil {
			reportApplyRefusal(ctx, in, runID, redactor, timeline, refusalCommented, retErr)
		}
	}()

	// Break-glass fail-fast: a justification that fails the policy (empty,
	// banned phrase, or below the minimum length) never starts a run. No PR
	// fetch, lock, credential, or engine call happens.
	if in.BreakGlass != nil {
		if err := checkBreakGlassJustification(ctx, in, redactor); err != nil {
			return nil, err
		}
	}

	// Trigger-mode enforcement (the binary is the source of truth for the
	// mode). apply.trigger selects exactly ONE initiation path: "comment"
	// (default) applies only from a /reeve apply comment; "merge" applies
	// only when the PR is merged. A request whose origin does not match the
	// configured mode is a deliberate no-op — never an error — so that a
	// mis-dispatched event (e.g. a merge event in a comment-mode repo, or a
	// comment in a merge-mode repo) can never force an apply. This is a flow
	// selector, not a gate: every downstream gate (approvals, checks,
	// preview freshness, locks, freeze) still applies unchanged on the path
	// that does match. Break-glass is an explicit, authorized emergency
	// override with its own strong authz + audit and is exempt from the
	// flow selector so the emergency lever works in either mode.
	if in.BreakGlass == nil {
		configuredMode := schemas.ApplyTriggerComment
		if in.Shared != nil {
			configuredMode = in.Shared.Apply.TriggerMode()
		}
		source := in.TriggerSource
		if source == "" {
			source = schemas.ApplyTriggerComment
		}
		if source != configuredMode {
			next := "comment `/reeve apply` to apply (apply.trigger: comment)"
			if configuredMode == schemas.ApplyTriggerMerge {
				next = "merge the PR to apply (apply.trigger: merge)"
			}
			slog.Info("apply skipped: trigger source does not match configured apply.trigger mode",
				"trigger_source", source, "configured_mode", configuredMode, "pr", in.PRNumber, "sha", in.CommitSHA,
				"next", next)
			return &ApplyOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
		}
	}

	// Resolve the authoritative PR snapshot once. The command runner does not
	// prefetch it, so head identity and every gate use the same VCS response.
	pr, err := in.VCS.GetPR(ctx, in.PRNumber)
	if err != nil {
		return nil, refuse("vcs", nextVCS, fmt.Errorf("get pr: %w", err))
	}
	if err := validateExpectedPRHead(in.ExpectedHeadSHA); err != nil {
		return nil, err
	}
	if in.ExpectedHeadSHA != "" {
		if err := comparePRHead(pr, in.ExpectedHeadSHA); err != nil {
			return nil, err
		}
		in.CommitSHA = in.ExpectedHeadSHA
		runID = runIdentity("apply", in.RunNumber, in.RunAttempt, in.CommitSHA)
	} else if pr.HeadSHA != "" {
		in.CommitSHA = pr.HeadSHA
		runID = runIdentity("apply", in.RunNumber, in.RunAttempt, in.CommitSHA)
	}
	slog.Debug("pr fetched", "number", in.PRNumber, "head_sha", pr.HeadSHA, "author", pr.Author, "base_ref", pr.BaseRef, "is_draft", pr.IsDraft, "is_fork", pr.IsFork)

	// OTEL root span for this run. Finished at return.
	ctx, endRun := in.OTEL.StartRunSpan(ctx, "apply", in.PRNumber, in.CommitSHA)
	// "outcome" is filled in along the way: explicit blocked/failed paths set
	// it directly; any error return that did not set a more specific outcome
	// is recorded as "error" so early failures never end the span "success".
	outcome := "success"
	defer func() {
		if retErr != nil && outcome == "success" {
			outcome = "error"
		}
		endRun(outcome)
	}()

	// Annotation: apply started.
	PostAnnotation(ctx, in.Annotations, annotations.EventApplyStarted,
		"", "", "", "", "", in.PRNumber, in.CommitSHA)

	timeline = newApplyTimeline(in.VCS, in.Blob, in.PRNumber, runID, in.RunNumber, in.CommitSHA, in.CIRunURL)
	timeline.add(ctx, "🚀", "apply starting", "")

	previewSnapshot, err := LoadPreviewSnapshot(ctx, in.Blob, in.PRNumber, in.CommitSHA)
	var previewLoadErr error
	previewLoadReason := ""
	if err != nil {
		previewLoadReason = redactor.Redact(err.Error())
		if in.BreakGlass == nil {
			return nil, &previewSnapshotLoadError{cause: err, detail: previewLoadReason}
		}
		previewLoadErr = err
		previewSnapshot = PreviewSnapshot{}
		slog.Warn("BREAK-GLASS requested with unavailable preview history", "error", previewLoadReason, "pr", in.PRNumber, "sha", in.CommitSHA)
	}

	// Already-applied guard: if this exact commit was fully applied before and
	// the caller didn't pass --force, there is nothing new to ship. Record it
	// on the timeline and exit success rather than re-running side effects.
	if !in.Force {
		if prior, _ := readAppliedState(ctx, in.Blob, in.PRNumber, in.CommitSHA); prior != nil {
			detail := fmt.Sprintf("commit %s was already applied on run #%d (%s). Comment `/reeve apply --force` to apply again.",
				shortSHA(in.CommitSHA), prior.RunNumber, prior.AppliedAt)
			timeline.add(ctx, "⏭️", "skipped", detail)
			slog.Info("apply skipped: already applied", "sha", in.CommitSHA, "prior_run", prior.RunNumber)
			return &ApplyOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
		}
	}

	// 1. Resolve affected stacks (same pipeline as preview).
	enum, err := in.Engine.EnumerateStacks(ctx, in.RepoRoot)
	if err != nil {
		return nil, refuse("discovery", nextDiscovery, fmt.Errorf("enumerate stacks: %w", err))
	}
	decls, filter := declarationsFromConfig(in.Config)
	declared := discovery.Resolve(enum, decls, filter)
	if err := discovery.ValidateUniqueRefs(declared); err != nil {
		return nil, refuse("discovery", nextDiscovery, fmt.Errorf("stack discovery: %w", err))
	}
	previewed, hasPreview := previewSnapshot.StackRefs()

	changed, err := in.VCS.ListChangedFiles(ctx, in.PRNumber)
	if err != nil {
		return nil, refuse("vcs", nextVCS, fmt.Errorf("list changed files: %w", err))
	}
	listedFiles := len(changed)
	changed, allOutside := scopeChangedFiles(changed, in.RepoPath)
	slog.Debug("changed files", "count", len(changed), "files", changed)
	cm := changeMappingFromConfig(in.Config)
	mapRes := discovery.AffectedDetailed(declared, changed, cm)
	target := mapRes.Stacks
	slog.Debug("apply target stacks", "count", len(target), "reason", mapRes.Reason)
	for _, s := range target {
		slog.Debug("target stack", "ref", s.Ref(), "path", s.Path)
	}

	// Bind the apply scope to what was previewed for THIS commit.
	//
	// Two things make a freshly-computed mapping unsafe here. First,
	// AffectedDetailed broadens to every stack the moment one changed file
	// maps to no stack, discarding the precise matches - fine for "show me
	// what might be affected", not for deciding what to apply. Second,
	// ListChangedFiles is a live diff against a moving base: if the base
	// advanced between preview and apply, the file list can differ from the
	// one the plan was built from, so the mapping can change under a commit
	// that never moved.
	//
	// The preview manifest is keyed by commit SHA and immutable, so it is
	// the only honest record of what was planned and approved. Apply
	// executes that set - never more.
	if hasPreview {
		bound := make([]discovery.Stack, 0, len(target))
		for _, s := range declared {
			if previewed[s.Ref()] {
				bound = append(bound, s)
			}
		}
		if dropped := scopeDelta(target, bound); len(dropped) > 0 {
			timeline.add(ctx, "🎯", "scope bound to plan", fmt.Sprintf(
				"apply targets the %d stack(s) previewed for %s; not applying %s, which this run's change mapping added but the plan did not cover",
				len(bound), shortSHA(in.CommitSHA), strings.Join(dropped, ", ")))
			slog.Warn("apply scope narrowed to the previewed set",
				"sha", in.CommitSHA, "previewed", len(bound), "mapped", len(target), "dropped", dropped)
		}
		target = bound
	} else if mapRes.Reason == discovery.ReasonBroadened {
		if previewLoadErr != nil {
			timeline.add(ctx, "⚠️", "scope reconstructed", fmt.Sprintf(
				"preview history is unavailable; apply targets the %d stack(s) the current changed-file mapping matched precisely, not every declared stack, because %s maps to no specific stack",
				len(mapRes.Matched), strings.Join(mapRes.Unmapped, ", ")))
			target = mapRes.Matched
		} else {
			// No preview manifest for this commit: every stack will fail the
			// preview gate anyway, but do not silently widen the blast radius
			// on the way there. Report it and keep the precise matches.
			timeline.add(ctx, "📡", "scope broadened", fmt.Sprintf(
				"changed files map to no specific stack (%s) and no plan exists for %s; not widening the apply to every stack",
				strings.Join(mapRes.Unmapped, ", "), shortSHA(in.CommitSHA)))
			target = mapRes.Matched
		}
	}

	// A live PR file list is a diff against a moving base. It may report no
	// files under this root even though the immutable preview for this HEAD
	// covered stacks. Only skip after the preview binding confirms there is
	// no planned stack to execute.
	if allOutside && len(target) == 0 {
		timeline.add(ctx, "⏭️", "skipped", fmt.Sprintf("no changed files are under the configured root %s", in.RepoPath))
		slog.Info("apply skipped: changes outside configured root", "root", in.RepoPath)
		return &ApplyOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
	}
	if mapRes.Reason == discovery.ReasonDocsOnly && len(target) == 0 {
		timeline.add(ctx, "⏭️", "skipped", "documentation/asset-only changes — no Pulumi stacks affected")
		slog.Info("apply skipped: docs-only changes")
		return &ApplyOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
	}

	if len(target) == 0 {
		timeline.add(ctx, "⏭️", "skipped", fmt.Sprintf(
			"no stack has a plan for %s; run a preview on this commit first", shortSHA(in.CommitSHA)))
		slog.Info("apply skipped: no previewed stacks for commit", "sha", in.CommitSHA)
		return &ApplyOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
	}

	// 2. Per-stack context: PR + checks + upstream-commits + approvals + CODEOWNERS.
	preCfg := toPreconditionsConfig(in.Shared)
	allowZero, zeroNote := zeroChecksOptIn(preCfg.AllowZeroChecks, in.AllowZeroChecks, changed, listedFiles)
	gi, err := gatherGateInputs(ctx, in.VCS, in.Shared, in.CommentApproval,
		in.PRNumber, pr, in.CommitSHA, changed,
		vcs.ChecksGreenOpts{
			IgnoreRunID:     in.CIRunID,
			IgnoreNames:     in.SelfCheckNames,
			AllowZeroChecks: allowZero,
		})
	if err != nil {
		return nil, refuse("vcs", nextVCS, err)
	}
	applyZeroChecksNote(gi, zeroNote)
	// Apply fails closed on an unreadable gate input: an API outage must not
	// silently pass a gate. The error is propagated so callers can tell
	// "checks failed" from "checks could not be evaluated".
	if gi.ChecksErr != nil {
		return nil, refuse("vcs", nextVCS, fmt.Errorf("evaluate checks_green: %w", gi.ChecksErr))
	}
	if gi.CompareErr != nil {
		return nil, refuse("vcs", nextVCS, fmt.Errorf("compare branches %s..%s: %w", pr.BaseRef, in.CommitSHA, gi.CompareErr))
	}
	checksGreen := gi.ChecksGreen
	upToDate := gi.UpToDate()
	behind := gi.Behind
	appCfg := gi.ApprovalsCfg
	rawApprovals := gi.RawApprovals
	coResolved := gi.Codeowners

	// Freeze config.
	freezeCfg := toFreezeConfig(in.Shared)
	ttl := LockTTL(in.Shared)

	// Pre-resolve team-slug membership once for every stack we're about to
	// process. Without this, a rule like `approvers: [my-org/sre]` would
	// only match if the literal string "my-org/sre" appeared in the
	// approvals - i.e. never. Expansion is per-org, so resolving once
	// outside the loop is correct and avoids hammering the VCS API.
	stackRules := make([]approvals.Rules, 0, len(target))
	for _, s := range target {
		stackRules = append(stackRules, approvals.Resolve(appCfg, s.Ref()))
	}
	// Break-glass internal_list may name "org/team" slugs; feed them into
	// the same expansion pass so membership checks can resolve.
	bgCfg := toBreakGlassConfig(in.Shared)
	if in.BreakGlass != nil && len(bgCfg.InternalList) > 0 {
		stackRules = append(stackRules, approvals.Rules{Approvers: bgCfg.InternalList})
	}
	// Also expand any teams referenced in CODEOWNERS so matchesOne can
	// resolve them. Without this, a path owned by @org/team that isn't in
	// any stack approval rule never gets expanded and the gate always fails.
	if co := codeownerApprovers(coResolved); len(co) > 0 {
		stackRules = append(stackRules, approvals.Rules{Approvers: co})
	}
	teamMembers, err := approvals.ExpandTeams(ctx, in.VCS, stackRules...)
	if err != nil {
		// Partial expansion is fine - log slugs that failed but proceed.
		// The unresolved slugs fall back to literal-match (which never
		// fires), so the gate fails closed for them.
		slog.Warn("team expansion partial", "err", err)
	}
	for slug, members := range teamMembers {
		slog.Debug("team expanded", "slug", slug, "members", members)
	}
	if len(teamMembers) == 0 {
		slog.Debug("team expansion returned no members - approvals will use literal matching only")
	}

	// Approval and check reads may take time. Re-read the live PR head after
	// them and before any lock, workload credential, or engine operation.
	if err := revalidatePRHead(ctx, in.VCS, in.PRNumber, in.ExpectedHeadSHA); err != nil {
		return nil, err
	}

	now := time.Now()

	// Break-glass authorization. The break_glass config comes from the PR
	// HEAD (self-add is by design). CODEOWNERS comes from the default
	// branch, so a CODEOWNERS edit in the PR grants nothing until merge.
	// The audit record flags same-PR modification of either below.
	// Fail-closed: unconfigured, unsupported-source, or unauthorized all
	// stop the run here - before any lock, credential, or engine call.
	var bgDecision *breakglass.Decision
	var bgTouched []string
	if in.BreakGlass != nil {
		bgTouched = breakglass.AuthorizingPathsTouched(changed)
		dec, bgErr := breakglass.Authorize(bgCfg, breakglass.Inputs{
			Actor:                   in.Actor,
			OwnedPaths:              coResolved,
			TeamMembers:             teamMembers,
			AuthorizingPathsTouched: bgTouched,
		})
		if bgErr != nil {
			// Only a delivered entry suppresses the deferred reporter.
			refusalCommented = timeline.add(ctx, "⛔", "break-glass refused", redactor.Redact(bgErr.Error())+". Next: "+nextBreakGlassConfig)
			outcome = "blocked"
			return nil, refuseBlocked("break_glass", nextBreakGlassConfig, fmt.Errorf("break-glass authorization: %w", bgErr))
		}
		if !dec.Authorized {
			detail := fmt.Sprintf("actor %s is not authorized: %s", in.Actor, strings.Join(dec.Trace, "; "))
			// Only a delivered entry suppresses the deferred reporter.
			refusalCommented = timeline.add(ctx, "⛔", "break-glass denied", redactor.Redact(detail)+". Next: "+nextBreakGlassDenied)
			outcome = "blocked"
			return nil, refuseBlocked("break_glass", nextBreakGlassDenied, fmt.Errorf("break-glass denied: %s", detail))
		}
		bgDecision = &dec
		// The justification is operator free text; it passes through the
		// redactor at every sink (log attr, timeline, audit, PR note). The
		// log handler wraps redaction too, so the attribute below never
		// emits a credential-shaped value.
		redactedJustification := redactor.Redact(in.BreakGlass.Justification)
		slog.Warn("BREAK-GLASS apply authorized",
			"actor", in.Actor, "source", dec.Source,
			"justification", redactedJustification,
			"authorizing_config_modified_in_pr", len(bgTouched) > 0)
		detail := fmt.Sprintf("actor %s authorized via %s — justification: %q", in.Actor, dec.Source, redactedJustification)
		if len(bgTouched) > 0 {
			detail += fmt.Sprintf(" — ⚠️ authorizing config modified in this PR (%s)", strings.Join(bgTouched, ", "))
		}
		timeline.add(ctx, "🚨", "break-glass override", detail)
		if previewLoadErr != nil {
			timeline.add(ctx, "⚠️", "preview history unavailable", "continuing under authorized break-glass: "+previewLoadReason)
		}

		// Break-glass intent audit: an emergency override MUST leave a
		// durable trace even if the process dies mid-apply, so the intent
		// entry is written BEFORE any lock, credential, or engine call - and
		// its write is a hard requirement: if the audit store can't record
		// the intent, the run refuses to start. ErrPreconditionFailed means
		// the entry already exists (a retried run) - already recorded, fine.
		if in.AuditWriter == nil {
			outcome = "blocked"
			return nil, refuse("audit", nextAudit, errors.New("break-glass apply requires an audit writer; refusing to run without a durable audit trail"))
		}
		intent := audit.Entry{
			RunID:      runID + "-intent",
			Op:         "apply",
			StartedAt:  start.UTC().Format(time.RFC3339),
			FinishedAt: time.Now().UTC().Format(time.RFC3339),
			Actor:      in.Actor,
			PR:         in.PRNumber,
			CommitSHA:  in.CommitSHA,
			Repo:       in.RepoFull,
			RunURL:     in.CIRunURL,
			Outcome:    "break_glass_intent",
			BreakGlass: &audit.BreakGlass{
				Justification:             redactor.Redact(in.BreakGlass.Justification),
				AuthorizedVia:             bgDecision.Source,
				AuthorizingConfigModified: len(bgTouched) > 0,
				AuthorizingPathsModified:  bgTouched,
			},
		}
		if err := in.AuditWriter.Write(ctx, intent); err != nil && !errors.Is(err, blob.ErrPreconditionFailed) {
			// Only a delivered entry suppresses the deferred reporter.
			refusalCommented = timeline.add(ctx, "⛔", "break-glass refused", "intent audit entry could not be written; refusing to apply. Next: "+nextAudit)
			return nil, refuse("audit", nextAudit, fmt.Errorf("break-glass intent audit write failed; refusing to apply: %w", err))
		}

		// The break-glass notification fires once the override is authorized
		// AND its intent audit entry is written, whatever the gates then decide. It announces an
		// emergency override in flight; the blocked stacks' gate comment is
		// the record of what did not run.
		if in.PRNumber > 0 && in.Notifications != nil {
			channels := BuildNotifyChannels(ctx, in.Notifications, in.Blob, in.VCS)
			bgSummaries := make([]summary.StackSummary, 0, len(target))
			for _, s := range target {
				bgSummaries = append(bgSummaries, summary.StackSummary{Project: s.Project, Stack: s.Name, Env: s.Env})
			}
			bgInput := PRNotifyInput{
				PR: in.PRNumber, CommitSHA: in.CommitSHA, RunURL: in.CIRunURL,
				PRTitle: pr.Title, PRAuthor: pr.Author, Stacks: bgSummaries,
			}
			if err := NotifyPREvent(ctx, channels, notify.EventBreakGlass, bgInput); err != nil {
				slog.Warn("notify break_glass failed", "err", err, "pr", in.PRNumber)
			}
		}
	}

	executionEnv, executionCleanup, err := iac.ExecutionEnv()
	if err != nil {
		return nil, refuse("runner", nextRunner, fmt.Errorf("prepare engine execution environment: %w", err))
	}
	defer executionCleanup()
	var credentialSource credentialAcquirer
	if in.AuthRegistry != nil {
		credentialCache := auth.NewCredentialCache(in.AuthRegistry)
		credentialSource = credentialCache
		defer func() {
			if err := credentialCache.Close(); err != nil {
				slog.Warn("credential cache cleanup failed", "err", err)
			}
		}()
	}
	stateEnv := executionEnv
	var stateSecrets map[string]struct{}

	// Plan locking is on when config asks for it AND the engine can execute
	// a saved plan AND there is a bucket to have stored one in. Resolved
	// once: a per-stack answer would let one stack apply a locked plan while
	// another silently re-planned.
	planLocking := in.Blob != nil && !in.Refresh && PlanLockingEnabled(in.Config) && EngineSupportsSavedPlans(in.Engine)
	if !planLocking && !in.Refresh && PlanLockingEnabled(in.Config) && in.Blob != nil {
		slog.Info("plan locking requested but the engine cannot execute a saved plan; applies will re-plan",
			"engine", in.Engine.Name())
	}
	if in.Refresh {
		timeline.add(ctx, "🔄", "refresh requested",
			"state is reconciled with live infrastructure before this apply; the applied change set is computed after the refresh, so it is not the plan the PR previewed")
	}

	// 3. Per-stack, two phases: gates first for EVERY target stack, then
	// the approved/applying announcement lists exactly the stacks that
	// passed, and only those go into the engine phase. A run whose gates
	// deny never announces "approved" or "applying" - the gate comment
	// already names the gate.
	summaries := make([]summary.StackSummary, 0, len(target))
	anyBlocked := false
	overriddenSeen := map[preconditions.GateID]bool{}
	var overriddenGates []string
	type applyPlan struct {
		s             discovery.Stack
		ss            summary.StackSummary
		prev          PreviewStatus
		stopHeartbeat func()
		// lockCtx is cancelled when the gate-phase heartbeat reports the
		// lock lost; lostReason holds what was observed.
		lockCtx    context.Context
		lostReason *atomic.Pointer[string]
	}
	var approved []applyPlan
	for _, s := range target {
		ss := summary.StackSummary{
			Project: s.Project, Stack: s.Name, Env: s.Env,
		}

		// Cancelled (SIGINT/SIGTERM or deadline): stop starting new stacks.
		// The stack that was mid-apply has already been marked failed; the
		// remaining ones are recorded as failed too so the run exits nonzero
		// and the operator can see they never applied. No lock was acquired
		// for them, so there is nothing to release.
		if ctx.Err() != nil {
			failStack(&ss, redactor, sourceCancelled, "run cancelled before this stack was applied: "+ctx.Err().Error(), nextCancelled)
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}

		// Lock acquire. Holder identity is PR+RunID: a concurrent run of
		// this same PR (double `/reeve apply`, workflow re-run) is refused
		// with ErrHeldBySamePR and must not proceed to apply.
		lock, acquired, err := in.Locks.TryAcquire(ctx, s.Project, s.Name, corelocks.Holder{
			PR: in.PRNumber, CommitSHA: in.CommitSHA, RunID: runID, Actor: in.Actor,
		}, ttl)
		if errors.Is(err, corelocks.ErrHeldBySamePR) {
			holderRun := "unknown"
			reason := ""
			if lock.Holder != nil {
				holderRun = lock.Holder.RunID
				reason = lock.Holder.HoldStatus(time.Now())
				if reason == "" {
					// A live holder that has not started its hold: the
					// apply is most likely still running.
					reason = fmt.Sprintf("the apply is most likely still running (lease expires %s)", lock.Holder.ExpiresAt)
				}
			}
			ss.Status = summary.StatusBlocked
			// Another run of this PR is live on the stack (its lease has not
			// ended). Once it ends, this PR's next run takes the lock over.
			ss.Error = fmt.Sprintf(
				"another run of PR #%d (%s) is running on %s now: %s. Next: %s",
				in.PRNumber, holderRun, s.Ref(), reason, nextSamePR)
			ss.Source = sourceLock
			ss.Next = nextSamePR
			anyBlocked = true
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}
		if err != nil {
			// The backend error can quote configuration (endpoints, bucket
			// paths, credentials); it reaches the PR comment and the CI log, so
			// failStack redacts it where the summary is built.
			failStack(&ss, redactor, sourceLockStore, fmt.Sprintf("lock acquire: %v", err), nextLockStore)
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}
		// Protect the lock for the entire gate-to-apply lifetime. Starting the
		// heartbeat only at this stack's engine call would let an earlier long
		// apply expire a later stack's lease and allow another PR to take it.
		// The heartbeat is refresh-only: a lost lock is reported once,
		// cancels lockCtx, and is never retaken.
		stopHeartbeat := func() {}
		lockCtx, cancelLock := context.WithCancel(ctx)
		lostReason := &atomic.Pointer[string]{}
		if acquired {
			stopRefresh := in.Locks.StartHeartbeat(ctx, s.Project, s.Name, corelocks.Holder{
				PR: in.PRNumber, CommitSHA: in.CommitSHA, RunID: runID, Actor: in.Actor,
			}, ttl, func(reason string) {
				lostReason.Store(&reason)
				cancelLock()
			})
			stopHeartbeat = func() {
				stopRefresh()
				cancelLock()
			}
		} else {
			cancelLock()
		}
		lockBlockedBy := 0
		lockReason := ""
		if !acquired && lock.Holder != nil {
			lockBlockedBy = lock.Holder.PR
			lockReason = lockBlockedReason(lock)
		}

		// Resolve rules + approvals for this stack. TeamMembers is the
		// pre-resolved expansion shared across all stacks in this run.
		rules := approvals.Resolve(appCfg, s.Ref())
		rules.TeamMembers = teamMembers
		approvalsRes := approvals.Evaluate(rules, rawApprovals, approvals.PR{
			Number: in.PRNumber, HeadSHA: gi.ApprovalPR.HeadSHA, Author: pr.Author,
			RepoPrivate: pr.RepoPrivate, IsFork: pr.IsFork, SameChanges: gi.ApprovalPR.SameChanges,
		}, coResolved, pr.Author, now)
		slog.Debug("approvals evaluated",
			"stack", s.Ref(),
			"satisfied", approvalsRes.Satisfied,
			"got", approvalsRes.Got,
			"needed", approvalsRes.TotalNeeded,
			"missing", approvalsRes.Missing,
			"trace", approvalsRes.Trace,
		)

		// Freeze check. The window name flows into preconditions.Inputs so
		// the gate's failure reason can identify which window blocked.
		inFreeze := false
		freezeName := ""
		if name, active, ferr := freezeActiveFor(freezeCfg, s.Ref(), now); ferr != nil {
			// Fail closed: if a window covering this stack can't be evaluated
			// (e.g. a bad cron expression), block rather than silently apply
			// through a freeze we couldn't check. Only the stacks that window
			// covers are affected.
			slog.Warn("freeze evaluation failed; blocking stack", "stack", s.Ref(), "err", ferr)
			inFreeze = true
			freezeName = "freeze evaluation failed: " + ferr.Error()
		} else if active {
			inFreeze = true
			freezeName = name
		}

		// Reuse the invocation-level preview snapshot for every stack gate.
		prev := previewSnapshot.StackStatus(s.Ref())
		slog.Debug("preview status", "stack", s.Ref(), "found", prev.Found, "succeeded", prev.Succeeded, "age", prev.Age)

		// Evaluate every independent gate before repository-controlled policy
		// code. A nil policy result makes that gate skip on this first pass.
		pcInputs := preconditions.Inputs{
			StackRef:           s.Ref(),
			PRIsFork:           pr.IsFork,
			PRIsDraft:          pr.IsDraft,
			ForkOptInAllowed:   in.Shared != nil && in.Shared.Apply.AllowForkPRs,
			UpToDate:           upToDate,
			CommitsBehind:      behind,
			ChecksGreen:        checksGreen,
			ChecksFailures:     gi.FailingChecks,
			HasFreshPreview:    prev.Found,
			PreviewAge:         prev.Age,
			PreviewSucceeded:   prev.Succeeded,
			ApprovalsSatisfied: approvalsRes.Satisfied,
			LockAcquirable:     acquired,
			LockBlockedByPR:    lockBlockedBy,
			LockHoldReason:     lockReason,
			InFreeze:           inFreeze,
			FreezeName:         freezeName,

			BreakGlass:                bgDecision != nil,
			BreakGlassOverrideFreeze:  bgCfg.OverrideFreeze,
			PreviewHistoryUnavailable: previewLoadErr != nil,
			PreviewHistoryError:       previewLoadReason,
		}
		pcResult := preconditions.Evaluate(preCfg, pcInputs)

		// Run hooks only after the independent gates pass, then evaluate the
		// policy result as the final gate decision for this stack.
		// The invocation redactor is reused: per-stack secrets registered
		// below accumulate, so later stacks mask earlier stacks' values too.
		hooks := HooksFromEngine(in.Config)
		if !pcResult.Blocked && len(hooks) > 0 {
			policyTarget := ss
			if prev.Plan != nil {
				policyTarget = *prev.Plan
			}
			policyPassed, policyResults, policyErr := RunPolicyForStack(ctx, hooks, s, policyTarget, redactor)
			if prev.Plan == nil || policyErr != nil {
				if policyErr != nil {
					slog.Warn("policy execution failed", "stack", s.Ref(), "err", policyErr)
				} else {
					slog.Warn("policy skipped: no preview plan to evaluate", "stack", s.Ref())
				}
				policyPassed = false
			}
			pcInputs.PolicyPassed = &policyPassed
			pcResult = preconditions.Evaluate(preCfg, pcInputs)
			if len(policyResults) > 0 {
				ss.FullPlan += policyRender(policyResults)
			}
		}
		for _, g := range pcResult.Overridden {
			if !overriddenSeen[g] {
				overriddenSeen[g] = true
				overriddenGates = append(overriddenGates, string(g))
			}
		}
		ss.Gates = gatesToTrace(pcResult)
		ss.BlockedBy = lockBlockedBy
		// The full trace stays at Debug; a block is reported at Info by
		// reportStack below with the failing gate, reason, and next step.
		slog.Debug("preconditions evaluated", "stack", s.Ref(), "blocked", pcResult.Blocked, "gates", ss.Gates)

		if pcResult.Blocked {
			if ss.Status == "" {
				ss.Status = summary.StatusBlocked
			}
			anyBlocked = true
			if acquired {
				stopHeartbeat()
				releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "gates blocked")
			} else if otherGateFailed(ss.Gates) && in.Locks != nil {
				// A run blocked by a non-lock gate loses its queue place, so its
				// reservation cannot become a ghost holder later.
				ss.Error = appendNote(ss.Error, dequeueBlockedRun(ctx, in.Locks, s, in.PRNumber, runID, ttl, redactor))
			}
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}

		// Gates passed for this stack: it joins the apply phase with the
		// heartbeat acquired above still running.
		approved = append(approved, applyPlan{s: s, ss: ss, prev: prev, stopHeartbeat: stopHeartbeat, lockCtx: lockCtx, lostReason: lostReason})
	}

	// The gates have now been evaluated for every target stack. Announce
	// approved + applying listing ONLY the stacks whose gates passed - a
	// blocked stack never appears in the announcement. A break-glass run
	// already announced its override at authorization time; approvals were
	// bypassed, not granted, so no approved event is sent.
	if len(approved) > 0 && in.PRNumber > 0 && in.Notifications != nil {
		channels := BuildNotifyChannels(ctx, in.Notifications, in.Blob, in.VCS)
		passingSummaries := make([]summary.StackSummary, 0, len(approved))
		for _, ap := range approved {
			passingSummaries = append(passingSummaries, ap.ss)
		}
		preInput := PRNotifyInput{
			PR: in.PRNumber, CommitSHA: in.CommitSHA, RunURL: in.CIRunURL,
			PRTitle: pr.Title, PRAuthor: pr.Author, Stacks: passingSummaries,
		}
		if bgDecision == nil {
			if err := NotifyPREvent(ctx, channels, notify.EventApproved, preInput); err != nil {
				slog.Warn("notify approved failed", "err", err, "pr", in.PRNumber)
			}
		}
		if err := NotifyPREvent(ctx, channels, notify.EventApplying, preInput); err != nil {
			slog.Warn("notify applying failed", "err", err, "pr", in.PRNumber)
		}
	}

	// 3b. Apply phase: only the stacks whose gates passed.
	pulumiLoginDone := false
	stateAuthAcquired := false
	for _, ap := range approved {
		s := ap.s
		ss := ap.ss
		prev := ap.prev
		stopHeartbeat := ap.stopHeartbeat
		lostReason := ap.lostReason

		// Cancelled during the earlier stacks' applies: this stack never
		// starts. The lock it holds from the gate phase is released; the
		// record says why.
		if ctx.Err() != nil {
			failStack(&ss, redactor, sourceCancelled, "run cancelled before this stack was applied: "+ctx.Err().Error(), nextCancelled)
			stopHeartbeat()
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "run cancelled before apply")
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}

		if !stateAuthAcquired {
			resolvedStateEnv, resolvedStateSecrets, stateCleanup, stateErr := resolveStateAuthEnv(ctx, in.Config, credentialSource)
			if stateErr != nil {
				failStack(&ss, redactor, sourceStateAuth, stateErr.Error(), nextStateAuth)
				stopHeartbeat()
				releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "state auth failed")
				summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
			defer stateCleanup()
			stateEnv = mergeEnv(executionEnv, resolvedStateEnv)
			stateSecrets = resolvedStateSecrets
			stateAuthAcquired = true
		}
		if !pulumiLoginDone {
			if loginErr := PulumiLogin(ctx, in.Config, stateEnv, stateSecrets); loginErr != nil {
				failStack(&ss, redactor, sourceStateAuth, loginErr.Error(), nextStateAuth)
				stopHeartbeat()
				releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "state login failed")
				summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
			pulumiLoginDone = true
		}

		// Gates green: resolve the stack credentials and run apply. The
		// invocation cache retains provider ownership until every stack exits.
		authEnv, authSecrets, authCleanup, aerr := resolveAuthEnv(ctx, in.AuthConfig, credentialSource, s.Ref(), auth.ModeApply, LocalAuth{})
		if aerr != nil {
			failStack(&ss, redactor, sourceAuth, aerr.Error(), nextAuth)
			stopHeartbeat()
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "auth resolve failed")
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			continue
		}
		authEnv = mergeEnv(stateEnv, authEnv)
		// Register only provider-marked secret VALUES (narrow registration):
		// region and path values stay readable in engine output.
		for v := range authSecrets {
			redactor.AddSecret(v)
		}
		for v := range stateSecrets {
			redactor.AddSecret(v)
		}

		// Plan locking: execute the plan artifact this commit's preview
		// saved, so the engine cannot compute a wider change set at apply
		// time. Scope binding above already fixed WHICH stacks apply; this
		// fixes WHAT each apply does.
		//
		// A missing artifact does not block: manifests written before plan
		// locking existed have no PlanKey, and an operator can turn locking
		// off. It is reported on the timeline instead, because "this apply
		// re-planned" is exactly the thing an operator must not have to
		// infer.
		lockedPlan := ""
		planCleanup := func() {}
		if planLocking && (prev.Plan == nil || prev.Plan.PlanKey == "") {
			slog.Info("plan locking: no saved plan for this stack; applying a fresh plan",
				"stack", s.Ref(), "sha", in.CommitSHA)
			timeline.add(ctx, "⚠️", "plan lock unavailable", fmt.Sprintf(
				"%s: the preview for %s stored no plan artifact; this apply computed a new plan",
				s.Ref(), shortSHA(in.CommitSHA)))
		} else if planLocking {
			path, cleanup, ferr := FetchPlanArtifact(ctx, in.Blob, prev.Plan.PlanKey)
			if ferr != nil {
				slog.Warn("plan locking: saved plan could not be fetched; applying a fresh plan",
					"stack", s.Ref(), "key", prev.Plan.PlanKey, "err", ferr)
				timeline.add(ctx, "⚠️", "plan lock unavailable", fmt.Sprintf(
					"%s: saved plan %s could not be read (%v); this apply computed a new plan",
					s.Ref(), prev.Plan.PlanKey, ferr))
			} else {
				lockedPlan = path
				planCleanup = cleanup
			}
		}

		stackCtx, endStack := in.OTEL.StartStackSpan(ctx, s.Project, s.Name, s.Env, "apply")
		stackStart := time.Now()
		// The gate-phase heartbeat lost the lock while earlier stacks
		// applied: this stack never starts, and the lock is not retaken.
		if p := lostReason.Load(); p != nil {
			failStack(&ss, redactor, sourceLock, fmt.Sprintf(
				"apply refused for %s: the lock was lost before its apply started (%s). Nothing was applied - no engine call ran. %s",
				s.Ref(), *p, nextLockLostBefore), nextLockLostBefore)
			endStack("lock-lost", time.Since(stackStart).Seconds())
			stopHeartbeat()
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "lock lost before apply")
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			PostAnnotation(ctx, in.Annotations, annotations.EventApplyFailed,
				s.Project, s.Name, s.Env, "refused", ss.Error, in.PRNumber, in.CommitSHA)
			continue
		}
		// The hold becomes persistent here: once the apply has started, the
		// lock never lapses on its own - expiry and heartbeat failure free
		// nothing - and it is released only by this run's successful
		// completion or an explicit unlock. Marking the hold is MANDATORY:
		// if the store refuses, the lock would silently keep expiring-lease
		// semantics (another PR could acquire it after expiry), which the
		// decided lock lifetime does not allow. So the engine does not
		// start: nothing has been applied, the stack errors with the
		// reason, and the acquired lock is released.
		runHolder := corelocks.Holder{PR: in.PRNumber, CommitSHA: in.CommitSHA, RunID: runID, Actor: in.Actor}
		if herr := in.Locks.MarkHeld(ctx, s.Project, s.Name, runHolder); herr != nil {
			failStack(&ss, redactor, sourceLockStore, fmt.Sprintf(
				"apply refused for %s: the lock hold could not be marked persistent (%v). Nothing was applied - no engine call ran. %s",
				s.Ref(), herr, nextHoldNotSecured), nextHoldNotSecured)
			endStack("hold-not-secured", time.Since(stackStart).Seconds())
			timeline.add(ctx, "🔒", "apply refused: lock hold not secured", fmt.Sprintf(
				"%s: the lock would have kept expiring-lease semantics (%v); the engine was not started and the lock was released.", s.Ref(), herr))
			stopHeartbeat()
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "hold not secured; nothing was applied")
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			PostAnnotation(ctx, in.Annotations, annotations.EventApplyFailed,
				s.Project, s.Name, s.Env, "refused", ss.Error, in.PRNumber, in.CommitSHA)
			continue
		}
		// The gate-phase heartbeat keeps refreshing the lease through the
		// engine call. When it reports the lock lost (force-unlock, reaper,
		// release) the engine context is cancelled - the existing SIGINT +
		// 30 s grace path - and the stack fails with the reason; the lock is
		// never retaken.
		engineCtx, cancelEngine := context.WithCancel(stackCtx)
		defer cancelEngine()
		stopLossWatch := context.AfterFunc(ap.lockCtx, func() {
			if lostReason.Load() != nil {
				cancelEngine()
			}
		})
		res, aerr := in.Engine.Apply(engineCtx, s, iac.ApplyOpts{
			Cwd:        absJoin(in.RepoRoot, s.Path),
			Env:        authEnv,
			TimeoutSec: ApplyTimeoutSec(in.Config),
			PlanPath:   lockedPlan,
			Refresh:    in.Refresh,
		})
		stopLossWatch()
		cancelEngine()
		stopHeartbeat()
		lockLost := ""
		if p := lostReason.Load(); p != nil {
			lockLost = *p
		}
		authCleanup()
		// The plan file is a copy of the engine's change set on the runner's
		// disk; drop it as soon as the engine is done with it rather than at
		// the end of the run.
		planCleanup()
		stackOutcome := "success"
		if lockLost != "" {
			// The lock was lost mid-apply: nobody else's state guarantees
			// are true of this run anymore. Fail the stack with what was
			// observed and what to do next; the lock is NOT retaken (the
			// release below can only remove queue entries a lost run has).
			aborted := fmt.Sprintf(
				"Apply aborted on %s: lock lost at %s (%s). Engine interrupted; resources may be partially applied. %s",
				s.Ref(), time.Now().UTC().Format(time.RFC3339), lockLost, nextLockLostDuring)
			failStack(&ss, redactor, sourceLock, aborted, nextLockLostDuring)
			stackOutcome = "aborted"
			endStack(stackOutcome, time.Since(stackStart).Seconds())
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "apply aborted on lock loss")
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			PostAnnotation(ctx, in.Annotations, annotations.EventApplyFailed,
				s.Project, s.Name, s.Env, "aborted", ss.Error, in.PRNumber, in.CommitSHA)
			continue
		}
		// Engine adapters report operational apply failures in ApplyResult.Error
		// with a nil Go error. Preserve their result metadata, then route both
		// failure shapes through the same persistent-hold path.
		if aerr == nil {
			ss.Counts = res.Counts
			ss.DurationMS = res.DurationMS
			ss.FullPlan = redactor.Redact(res.Output)
			in.OTEL.RecordStackChanges(ctx, s.Project, s.Name, res.Counts.Add, res.Counts.Change, res.Counts.Delete, res.Counts.Replace)
		}
		if aerr != nil || res.Error != "" {
			failureText := res.Error
			if aerr != nil {
				failureText = aerr.Error()
			}
			failStack(&ss, redactor, sourceEngine, failureText, nextEngineHeld)
			stackOutcome = "error"
			endStack(stackOutcome, time.Since(stackStart).Seconds())

			// The hold persists: a lock held by an apply never lapses on
			// its own - released only by this run's success (which this
			// was not) or an explicit unlock. Record why: outcome, run
			// URL, audit record key, time - everyone who meets this lock
			// sees them until it is released.
			outcome := "failed"
			if countPassed(summaries) > 0 {
				outcome = "partial"
			}
			if ctx.Err() != nil || errors.Is(aerr, context.Canceled) {
				outcome = "interrupted"
			}
			key := auditKeyForRun(start, runID)
			hold := lockHoldDetail(s.Ref(), in.PRNumber, runID, outcome, in.CIRunURL, key)
			if in.Locks != nil {
				// The run context may be cancelled (interrupted applies);
				// the outcome record rides a short detached deadline like
				// the terminal writes, so an interrupted run still records
				// why its lock stays. A transient CAS refusal is retried
				// within that window; if it still fails, the hold remains
				// with NO recorded reason and the log says exactly that.
				rctx, rcancel := terminalContext(ctx)
				var rerr error
				for attempt := 1; attempt <= recordOutcomeAttempts; attempt++ {
					rerr = in.Locks.RecordOutcome(rctx, s.Project, s.Name, runHolder, outcome, in.CIRunURL, key)
					if rerr == nil || rctx.Err() != nil {
						break
					}
					if attempt < recordOutcomeAttempts {
						select {
						case <-rctx.Done():
						case <-time.After(recordOutcomeRetryBackoff * time.Duration(attempt)):
						}
					}
				}
				rcancel()
				if rerr != nil {
					slog.Error("hold outcome could not be recorded after retries; the lock REMAINS HELD with no recorded reason - validate the stack's real state before unlocking",
						"stack", s.Ref(), "pr", in.PRNumber, "run_id", runID,
						"intended_outcome", outcome, "run_url", in.CIRunURL,
						"err", redactor.Redact(rerr.Error()))
				}
			}
			// Error level: an apply failed mid-flight and its lock stays.
			slog.Error("apply failed mid-flight; the lock stays held with the reason",
				"stack", s.Ref(), "pr", in.PRNumber, "run_id", runID,
				"outcome", outcome, "run_url", in.CIRunURL, "audit_key", key,
				"err", redactor.Redact(failureText))
			// The interrupted run's context is already cancelled. Use a detached
			// terminal context for the timeline and PR notice so both still land.
			nctx, ncancel := terminalContext(ctx)
			// The timeline entry carries the held-lock fact and pointers
			// next to the failure, so the run record itself says why the
			// lock did not release.
			timeline.add(nctx, "🔒", "lock stays held: "+s.Ref(), redactor.Redact(hold))
			// Tell the PR: the commenter sees the failure and the held-lock
			// fact next to it, not only in the CI log.
			if in.VCS != nil && in.PRNumber > 0 {
				if cerr := in.VCS.PostComment(nctx, in.PRNumber, redactor.Redact(hold)); cerr != nil {
					slog.Warn("could not post the held-lock notice", "stack", s.Ref(), "pr", in.PRNumber, "err", cerr)
				}
			}
			ncancel()
			summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
			PostAnnotation(ctx, in.Annotations, annotations.EventApplyFailed,
				s.Project, s.Name, s.Env, "failed", ss.Error, in.PRNumber, in.CommitSHA)
			continue
		}
		endStack(stackOutcome, time.Since(stackStart).Seconds())
		if res.Counts.Total() == 0 {
			ss.Status = summary.StatusNoOp
		} else {
			ss.Status = summary.StatusPlanned
		}
		releaseAppliedOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl)
		summaries = append(summaries, reportStack("apply", ss, in.PRNumber, in.Actor, redactor))
	}

	// 4. Render apply comment.
	sortMode := "status_grouped"
	if in.Shared != nil && in.Shared.Comments.Sort != "" {
		sortMode = in.Shared.Comments.Sort
	}
	commentStyle := commentStyleFor(in.Shared)
	dur := int(time.Since(start).Seconds())
	var bgNote *render.BreakGlassNote
	if bgDecision != nil {
		bgNote = &render.BreakGlassNote{
			Actor:              in.Actor,
			Justification:      redactor.Redact(in.BreakGlass.Justification),
			AuthorizedVia:      bgDecision.Source,
			Overridden:         overriddenGates,
			ConfigModifiedInPR: len(bgTouched) > 0,
		}
	}
	applyIn := render.ApplyInput{
		RunNumber:   in.RunNumber,
		CommitSHA:   in.CommitSHA,
		DurationSec: dur,
		CIRunURL:    in.CIRunURL,
		Stacks:      summaries,
		SortMode:    sortMode,
		Style:       commentStyle,
		StackView:   stackView(in.Shared),
		BreakGlass:  bgNote,
	}
	body, trim := render.ApplyTrimmed(applyIn)
	// Terminal persistence: once the run context has been cancelled the
	// remaining writes (manifest, timeline, comment, notify, audit) run on a
	// short detached deadline so the run's outcome is still recorded before
	// the CI runner kills the process.
	pctx, endTerminal := terminalContext(ctx)
	defer endTerminal()

	// 5. Write run manifest. A failure here must NOT short-circuit the
	// terminal reporting below: infrastructure has (potentially) already
	// changed, so the audit entry, timeline event, and PR comment are still
	// written best-effort - each independently - and the run exits nonzero
	// at the end with a clear message.
	manifestErr := writeApplyManifest(pctx, in.Blob, in.PRNumber, runID, summaries, in.CommitSHA)
	if manifestErr != nil {
		// The error may echo bucket paths, endpoints, or credential-shaped
		// values. Redact once, use the masked text at every sink: job log,
		// timeline, PR comment. The stack results above still reflect what
		// actually applied; the run exits nonzero with the reason.
		manifestMsg := redactor.Redact(manifestErr.Error())
		slog.Error("apply manifest persistence failed - infra may have changed; recording outcome on the PR anyway",
			"err", manifestMsg, "run_id", runID, "pr", in.PRNumber)
		timeline.add(pctx, "⚠️", "manifest persistence failed", manifestMsg)
		body += fmt.Sprintf("\n\n> [!WARNING]\n> **Run manifest persistence failed.** The stack results above reflect what actually applied, but the run manifest could not be written to blob storage (`%s`). The run exits nonzero; investigate the storage backend before re-running.", manifestMsg)
	}

	// 5b. Timeline terminal event + applied-state pointer. Only a fully clean
	// run (no failures, nothing blocked) records the applied marker, so a
	// blocked/failed run can be safely re-run without tripping the guard.
	finalOutcome := aggregateOutcome(summaries, anyBlocked)
	switch finalOutcome {
	case "failed":
		timeline.add(pctx, "🔴", "failed", failedStacksDetail(summaries))
	case "blocked":
		timeline.add(pctx, "🔒", "blocked", blockedStacksDetail(summaries))
	default:
		timeline.add(pctx, "✅", "applied", changedStacksDetail(summaries))
		// The run is fully done - leave every lock the PR still appears in
		// (queues on stacks a previous run wanted but this one no longer
		// targets, plus the just-released holders as no-ops). RunID-scoped,
		// so a different live run of the same PR keeps its holds.
		if in.Locks != nil && in.PRNumber > 0 {
			// force=true: this is the finishing run clearing its own
			// runID-scoped entries; its lease may still look active.
			if n, _, err := in.Locks.UnlockPRAll(pctx, in.PRNumber, runID, ttl, true); err != nil {
				slog.Warn("lock unlock sweep failed", "pr", in.PRNumber, "err", err)
			} else if n > 0 {
				slog.Info("removed lock entries after successful apply", "pr", in.PRNumber, "locks", n)
			}
		}
		if err := writeAppliedState(pctx, in.Blob, AppliedState{
			CommitSHA: in.CommitSHA, RunID: runID, RunNumber: in.RunNumber,
			AppliedAt: time.Now().UTC().Format(time.RFC3339), PR: in.PRNumber,
		}); err != nil {
			// Non-fatal: the apply shipped; a missing pointer only means a
			// future re-run won't be auto-skipped.
			slog.Warn("write applied-state failed", "err", err, "sha", in.CommitSHA)
		}
	}

	// 6. Post PR comment. A comment failure no longer short-circuits the
	// notify + audit steps below (each terminal write is independent); it is
	// carried to the final return so the run still exits nonzero.
	var commentErr error
	if in.VCS != nil && in.PRNumber > 0 {
		var cerr error
		switch commentStyle {
		case render.StyleAppend:
			marker := render.DashboardMarker(commentStyle, in.CommitSHA)
			if parts := render.ApplyParts(applyIn, overflowFor(in.Shared), marker); len(parts) > 0 {
				cerr = postAppendBoard(pctx, in.VCS, in.PRNumber, "apply", parts, summaries)
			} else {
				logTrimmed("apply", summaries, trim)
				cerr = in.VCS.PostComment(pctx, in.PRNumber, body)
			}
		default:
			// One marker helper for preview and apply: under `section` this is
			// the commit's board, so the apply lands on the same comment the
			// preview of this SHA wrote.
			marker := render.DashboardMarker(commentStyle, in.CommitSHA)
			if parts := render.ApplyParts(applyIn, overflowFor(in.Shared), marker); len(parts) > 0 {
				cerr = postBoard(pctx, in.VCS, in.PRNumber, "apply", parts, marker, summaries)
			} else {
				logTrimmed("apply", summaries, trim)
				cerr = postSingleBoard(pctx, in.VCS, in.PRNumber, "apply", body, marker)
			}
		}
		if cerr != nil {
			commentErr = fmt.Errorf("post pr comment: %w", cerr)
			slog.Error("apply PR comment failed - continuing terminal reporting",
				"err", cerr, "pr", in.PRNumber, "run_id", runID)
		}
	}

	// 7. Notifications (run last, capture everything above). The apply has
	// already shipped at this point; a notification failure must not abort
	// the run.
	if in.PRNumber > 0 && in.Notifications != nil {
		channels := BuildNotifyChannels(pctx, in.Notifications, in.Blob, in.VCS)
		ev := ApplyOutcomeEvent(summaries, anyBlocked)
		if err := NotifyPREvent(pctx, channels, ev, PRNotifyInput{
			PR: in.PRNumber, CommitSHA: in.CommitSHA, RunURL: in.CIRunURL,
			PRTitle: pr.Title, PRAuthor: pr.Author, Stacks: summaries,
		}); err != nil {
			slog.Warn("notify applied failed", "err", err, "pr", in.PRNumber, "event", ev)
		}
	}

	// 8. Audit log. Side effects (apply, PR comment, Slack) have already
	// shipped, so a write failure is logged loudly but not propagated -
	// returning an error here would falsely tell the caller the run failed.
	if in.AuditWriter != nil {
		entry := audit.Entry{
			RunID:      runID,
			Op:         "apply",
			StartedAt:  start.UTC().Format(time.RFC3339),
			FinishedAt: time.Now().UTC().Format(time.RFC3339),
			Actor:      in.Actor,
			PR:         in.PRNumber,
			CommitSHA:  in.CommitSHA,
			Repo:       in.RepoFull,
			RunURL:     in.CIRunURL,
			Outcome:    aggregateOutcome(summaries, anyBlocked),
			Stacks:     toAuditStacks(summaries),
			DurationMS: time.Since(start).Milliseconds(),
		}
		if bgDecision != nil {
			entry.BreakGlass = &audit.BreakGlass{
				Justification:             redactor.Redact(in.BreakGlass.Justification),
				AuthorizedVia:             bgDecision.Source,
				OverriddenGates:           overriddenGates,
				AuthorizingConfigModified: len(bgTouched) > 0,
				AuthorizingPathsModified:  bgTouched,
			}
		}
		if err := in.AuditWriter.Write(pctx, entry); err != nil && !errors.Is(err, blob.ErrPreconditionFailed) {
			slog.Error("audit write failed - run already shipped",
				"err", err, "run_id", runID, "pr", in.PRNumber)
		}
	}

	outcome = aggregateOutcome(summaries, anyBlocked)
	runEvent := annotations.EventApplyCompleted
	if outcome == "failed" {
		runEvent = annotations.EventApplyFailed
	}
	PostAnnotation(pctx, in.Annotations, runEvent,
		"", "", "", outcome, "", in.PRNumber, in.CommitSHA)

	failedRefs := failedStackRefs(summaries)
	result := &ApplyOutput{
		Stacks:       summaries,
		CommentBody:  body,
		RunID:        runID,
		DurationSec:  dur,
		Blocked:      anyBlocked,
		Failed:       len(failedRefs) > 0,
		FailedStacks: failedRefs,
	}
	// Post-apply persistence failure: everything above was still reported
	// best-effort (timeline, comment, notify, audit), but the run must exit
	// nonzero - infra changed and part of the durable record is missing.
	// The returned error reaches the job log and the action summary, so its
	// TEXT is redacted like every other sink, while callers keep
	// errors.Is/errors.As against the cause (a typed wrapper, not a
	// fmt.Errorf with the text inlined).
	if perr := errors.Join(manifestErr, commentErr); perr != nil {
		return result, &redactedPersistenceError{cause: perr, outcome: outcome, text: redactor.Redact(perr.Error())}
	}
	return result, nil
}

// redactedPersistenceError carries the post-apply persistence failure with a
// redacted Error() text and the original cause chain intact - callers can
// still errors.Is(err, blob.ErrPreconditionFailed) or errors.As against the
// store error while the printed text stays masked.
type redactedPersistenceError struct {
	cause   error
	outcome string
	text    string
}

func (e *redactedPersistenceError) Error() string {
	return fmt.Sprintf("apply run finished (outcome=%s) but post-apply persistence failed: %s", e.outcome, e.text)
}

func (e *redactedPersistenceError) Unwrap() error { return e.cause }

// failedStackRefs returns the refs of stacks whose apply errored, in run
// order. Non-empty means the run must surface a nonzero exit.
func failedStackRefs(ss []summary.StackSummary) []string {
	var refs []string
	for _, s := range ss {
		if s.Status == summary.StatusError {
			refs = append(refs, s.Ref())
		}
	}
	return refs
}

func gatesToTrace(r preconditions.Result) []summary.GateTrace {
	out := make([]summary.GateTrace, 0, len(r.Gates))
	for _, g := range r.Gates {
		out = append(out, summary.GateTrace{
			Gate:    string(g.Gate),
			Outcome: string(g.Outcome),
			Reason:  g.Reason,
		})
	}
	return out
}

// terminalGrace bounds best-effort terminal writes (lock release, status
// comment, audit entry) once the run context has been cancelled. GitHub
// Actions sends SIGTERM and SIGKILLs ~7.5s later, so the budget must stay
// comfortably under that window.
const terminalGrace = 5 * time.Second

// terminalContext returns ctx unchanged while the run is alive. Once ctx
// has been cancelled (signal, deadline), it returns a detached context with
// a short deadline so terminal best-effort writes can still land before the
// process is killed - a cancelled Actions job must release its locks, not
// pin them for the full lease ttl.
func terminalContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if ctx.Err() == nil {
		return ctx, func() {}
	}
	return context.WithTimeout(context.WithoutCancel(ctx), terminalGrace)
}

// releaseLockOrLog releases a per-stack lock and logs a warning on failure
// instead of swallowing the error. The lock-release path needs to be
// best-effort (the work has already happened or been declined), but a silent
// drop hid leaks until the reaper noticed - operators need a signal.
// Release is RunID-scoped: only the run that holds the lock frees it, so a
// concurrent run of the same PR cannot have its lease pulled out from under
// it. ttl bounds the lease of any holder promoted from the queue. A
// cancelled run context is swapped for a short detached one so the release
// still lands during the CI kill grace window.
// countPassed reports how many stack summaries already carried a successful
// apply (planned or no-op) - the partial/failed discriminator for the hold
// outcome.
func countPassed(ss []summary.StackSummary) int {
	n := 0
	for _, s := range ss {
		if s.Status == summary.StatusPlanned || s.Status == summary.StatusNoOp {
			n++
		}
	}
	return n
}

// recordOutcomeAttempts bounds the retry of a failed outcome record within
// the detached terminal window; a CAS store that stays dead leaves the hold
// without a recorded reason, and the failure log says exactly that.
const (
	recordOutcomeAttempts     = 3
	recordOutcomeRetryBackoff = 100 * time.Millisecond
)

// auditKeyForRun mirrors internal/audit's key layout: the write-once entry
// keyed by the run's start date and run id. This is the pointer rendered
// next to a held-lock reason.
func auditKeyForRun(started time.Time, runID string) string {
	utc := started.UTC()
	return fmt.Sprintf("audit/%04d/%02d/%02d/%s.json", utc.Year(), int(utc.Month()), utc.Day(), runID)
}

// lockHoldDetail renders the machine-checked facts of a held lock: who
// holds it, why it is still held, and where the full detail is. Everything
// reaching this text is redacted at render time by the callers.
func lockHoldDetail(stack string, pr int, runID, outcome, runURL, auditKey string) string {
	detail := fmt.Sprintf(
		"⚠️ The lock for %s is STILL HELD by PR #%d (run `%s`, outcome `%s`).\n\nA lock held by an apply never lapses on its own: it is released only by that run's successful completion or an explicit unlock. The stack's real state must be validated (run `/reeve preview` or inspect the run) before the lock is cleared.",
		stack, pr, runID, outcome)
	if runURL != "" {
		detail += fmt.Sprintf("\n- Run: %s", runURL)
	}
	if auditKey != "" {
		detail += fmt.Sprintf("\n- Audit record: `%s`", auditKey)
	}
	detail += fmt.Sprintf("\n\nThe apply failed; the resources may be partially applied. This PR keeps the lock: fix the change and run `/reeve apply` again. Only a successful apply or `/reeve unlock %s --force` releases it.", stack)
	return detail
}

// lockBlockedReason renders what another run sees when its lock gate finds
// a held lock: holder, the hold facts (outcome, run URL, audit key - or the
// run-most-likely-died state), and the next step.
func lockBlockedReason(l corelocks.Lock) string {
	if l.Holder == nil {
		return ""
	}
	reason := fmt.Sprintf("held by PR #%d", l.Holder.PR)
	if status := l.Holder.HoldStatus(time.Now()); status != "" {
		reason += " (" + status + ")"
	}
	reason += " - the stack's real state must be validated before the lock is cleared"
	return reason
}

func releaseLockOrLog(ctx context.Context, store *blocks.Store, project, stack string, pr int, runID string, ttl time.Duration, reason string) {
	if store == nil {
		return
	}
	rctx, cancel := terminalContext(ctx)
	defer cancel()
	if _, err := store.Release(rctx, project, stack, pr, runID, ttl); errors.Is(err, corelocks.ErrHoldKept) {
		slog.Info("lock hold kept for the PR: only a successful apply or an explicit unlock releases it",
			"project", project, "stack", stack, "pr", pr, "run_id", runID, "reason", reason)
	} else if err != nil {
		slog.Warn("lock release failed",
			"project", project, "stack", stack, "pr", pr, "run_id", runID, "reason", reason, "err", err)
	}
}

// releaseAppliedOrLog frees the lock after the stack applied successfully,
// including a started hold. It is the only automatic release of a hold.
func releaseAppliedOrLog(ctx context.Context, store *blocks.Store, project, stack string, pr int, runID string, ttl time.Duration) {
	if store == nil {
		return
	}
	rctx, cancel := terminalContext(ctx)
	defer cancel()
	if _, err := store.ReleaseApplied(rctx, project, stack, pr, runID, ttl); err != nil {
		slog.Warn("lock release after successful apply failed",
			"project", project, "stack", stack, "pr", pr, "run_id", runID, "err", err)
	}
}

func writeApplyManifest(ctx context.Context, store blob.Store, pr int, runID string, stacks []summary.StackSummary, sha string) error {
	if store == nil {
		return nil
	}
	m := manifest{
		RunID: runID, PR: pr, CommitSHA: sha, Op: "apply",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
		Stacks:    stacks,
	}
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	key := fmt.Sprintf("runs/pr-%d/%s/manifest.json", pr, runID)
	if pr == 0 {
		key = fmt.Sprintf("runs/local/%s/manifest.json", runID)
	}
	_, err = store.Put(ctx, key, bytes.NewReader(data))
	return err
}

func toAuditStacks(ss []summary.StackSummary) []audit.Stack {
	out := make([]audit.Stack, 0, len(ss))
	for _, s := range ss {
		out = append(out, audit.Stack{
			Ref:    s.Ref(),
			Env:    s.Env,
			Status: string(s.Status),
			Add:    s.Counts.Add, Change: s.Counts.Change,
			Delete: s.Counts.Delete, Replace: s.Counts.Replace,
			DurationMS: s.DurationMS,
			Error:      s.Error,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Ref < out[j].Ref })
	return out
}

func aggregateOutcome(ss []summary.StackSummary, anyBlocked bool) string {
	for _, s := range ss {
		if s.Status == summary.StatusError {
			return "failed"
		}
	}
	if anyBlocked {
		return "blocked"
	}
	return "success"
}

// scopeDelta returns the refs present in mapped but absent from bound - the
// stacks a freshly-computed change mapping would have applied that the plan
// for this commit never covered.
func scopeDelta(mapped, bound []discovery.Stack) []string {
	have := make(map[string]bool, len(bound))
	for _, s := range bound {
		have[s.Ref()] = true
	}
	var out []string
	for _, s := range mapped {
		if !have[s.Ref()] {
			out = append(out, s.Ref())
		}
	}
	sort.Strings(out)
	return out
}
