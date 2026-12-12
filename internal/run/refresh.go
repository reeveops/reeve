package run

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/reeveops/reeve/internal/audit"
	"github.com/reeveops/reeve/internal/auth"
	"github.com/reeveops/reeve/internal/blob"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/discovery"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
	"github.com/reeveops/reeve/internal/core/preconditions"
	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/core/summary"
	"github.com/reeveops/reeve/internal/iac"
	"github.com/reeveops/reeve/internal/vcs"
)

// refreshEngine is what run/refresh.go needs from an IaC adapter.
type refreshEngine interface {
	Engine
	iac.Refresher
	Capabilities() iac.Capabilities
}

// refreshVCS is the narrow VCS surface a refresh needs: the PR (for the
// fork/draft gates and the head SHA), its changed files (for scoping), and
// somewhere to report.
type refreshVCS interface {
	prReader
	commentPoster
	GetPR(ctx context.Context, number int) (*vcs.PR, error)
}

// RefreshInput wires dependencies and run context for a refresh.
type RefreshInput struct {
	PRNumber        int
	CommitSHA       string
	ExpectedHeadSHA string
	RunNumber       int
	RunAttempt      int
	CIRunURL        string
	RepoRoot        string
	RepoPath        string // RepoRoot relative to the VCS repository root.
	RepoFull        string
	Actor           string
	Engine          refreshEngine
	Config          *schemas.Engine
	Shared          *schemas.Shared
	AuthConfig      *schemas.Auth
	AuthRegistry    *auth.Registry
	Blob            blob.Store
	Locks           *blocks.Store
	VCS             refreshVCS // nil for --local
	AuditWriter     *audit.Writer
	// DryRun reports what a refresh would reconcile and writes no state.
	DryRun bool
	// All refreshes every declared stack instead of the ones this PR's
	// changed files map to. State drifts for reasons unrelated to the PR, so
	// "refresh everything" is a legitimate ask - it is just not the default,
	// because a PR-scoped command that silently touched every stack's state
	// is the same blast-radius surprise apply used to have.
	All bool
	// Local skips VCS entirely and refreshes every declared stack.
	Local bool
}

// RefreshOutput bundles the artifacts of a refresh run.
type RefreshOutput struct {
	Stacks      []summary.StackSummary
	CommentBody string
	RunID       string
	DurationSec int
	Failed      bool
	Blocked     bool
}

// Refresh reconciles engine state with live infrastructure for the stacks
// in scope. It changes no infrastructure - it rewrites the engine's record
// of it - which is why its gate set differs from apply's:
//
//	enforced: fork-PR policy, draft PR, freeze windows, per-stack locks
//	not enforced: approvals, required checks, preview freshness
//
// The gates that are missing are the ones that gate a CHANGE SET, and a
// refresh has none: there is no plan to be stale, nothing to approve, and
// no relationship to the PR's diff. What remains is the set that protects
// concurrent operations (locks) and scheduled quiet periods (freeze).
// Authorization comes from the same comment-authorization check that
// dispatches every other reeve command.
//
// It is still a state mutation, so every stack is refreshed under its own
// lock and the run is audited.
func Refresh(ctx context.Context, in RefreshInput) (*RefreshOutput, error) {
	// The invocation redactor covers the log sink for the whole command:
	// registered credential values mask from the moment they resolve.
	redactor, releaseRedactor := InstallInvocationRedactor(in.Shared)
	defer releaseRedactor()
	start := time.Now()
	runID := runIdentity("refresh", in.RunNumber, in.RunAttempt, in.CommitSHA)

	if !in.Engine.Capabilities().SupportsRefresh {
		return nil, fmt.Errorf("engine %s does not support refresh", in.Engine.Name())
	}
	var pr *vcs.PR
	if !in.Local && in.VCS != nil {
		var err error
		pr, err = in.VCS.GetPR(ctx, in.PRNumber)
		if err != nil {
			return nil, fmt.Errorf("get pr: %w", err)
		}
		if err := validateExpectedPRHead(in.ExpectedHeadSHA); err != nil {
			return nil, err
		}
		if in.ExpectedHeadSHA != "" {
			if err := comparePRHead(pr, in.ExpectedHeadSHA); err != nil {
				return nil, err
			}
			in.CommitSHA = in.ExpectedHeadSHA
			runID = runIdentity("refresh", in.RunNumber, in.RunAttempt, in.CommitSHA)
		} else if pr.HeadSHA != "" {
			in.CommitSHA = pr.HeadSHA
			runID = runIdentity("refresh", in.RunNumber, in.RunAttempt, in.CommitSHA)
		}
	}
	enum, err := in.Engine.EnumerateStacks(ctx, in.RepoRoot)
	if err != nil {
		return nil, fmt.Errorf("enumerate stacks: %w", err)
	}
	decls, filter := declarationsFromConfig(in.Config)
	declared := discovery.Resolve(enum, decls, filter)
	if err := discovery.ValidateUniqueRefs(declared); err != nil {
		return nil, fmt.Errorf("stack discovery: %w", err)
	}

	target := declared
	if pr != nil {
		forkOptIn := in.Shared != nil && in.Shared.Apply.AllowForkPRs
		if pr.IsDraft {
			return nil, refuseBlocked(string(preconditions.GateDraft), "mark the PR ready for review, then comment `/reeve refresh`",
				fmt.Errorf("PR #%d is in draft - convert to ready for review before refreshing state", in.PRNumber))
		}
		if pr.IsFork && !forkOptIn {
			return nil, refuseBlocked(string(preconditions.GateFork), "a maintainer comments `/reeve refresh` on a same-repo branch. Fork refreshes stay off unless a repo admin enables them (https://github.com/reeveops/reeve/blob/master/docs/auth.md#fork-pr-policy)",
				fmt.Errorf("PR #%d is from a fork - refresh writes engine state and is denied by default; see docs/auth.md#fork-pr-policy", in.PRNumber))
		}
		if !in.All {
			changed, cerr := in.VCS.ListChangedFiles(ctx, in.PRNumber)
			if cerr != nil {
				return nil, fmt.Errorf("list changed files: %w", cerr)
			}
			changed, _ = scopeChangedFiles(changed, in.RepoPath)
			// Same anti-broadening rule apply uses: a changed file that maps
			// to no stack must not turn a scoped command into a global one.
			res := discovery.AffectedDetailed(declared, changed, changeMappingFromConfig(in.Config))
			target = res.Stacks
			if res.Reason == discovery.ReasonBroadened {
				slog.Info("refresh scope: changed files map to no specific stack; refreshing only the precise matches",
					"unmapped", res.Unmapped)
				target = res.Matched
			}
		}
	}
	if len(target) == 0 {
		return &RefreshOutput{RunID: runID, DurationSec: int(time.Since(start).Seconds())}, nil
	}
	if err := revalidatePRHead(ctx, in.VCS, in.PRNumber, in.ExpectedHeadSHA); err != nil {
		return nil, err
	}
	executionEnv, executionCleanup, err := iac.ExecutionEnv()
	if err != nil {
		return nil, fmt.Errorf("prepare engine execution environment: %w", err)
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
	stateEnv, stateSecrets, stateCleanup, err := resolveStateAuthEnv(ctx, in.Config, credentialSource)
	if err != nil {
		return nil, err
	}
	defer stateCleanup()
	stateEnv = mergeEnv(executionEnv, stateEnv)

	freezeCfg := toFreezeConfig(in.Shared)
	ttl := LockTTL(in.Shared)
	now := time.Now()

	summaries := make([]summary.StackSummary, 0, len(target))
	anyBlocked, anyFailed := false, false
	pulumiLoginDone := false
	for _, s := range target {
		ss := summary.StackSummary{Project: s.Project, Stack: s.Name, Env: s.Env}
		if ctx.Err() != nil {
			failStack(&ss, redactor, sourceCancelled, "run cancelled before this stack was refreshed: "+ctx.Err().Error(), nextCancelled)
			anyFailed = true
			summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
			continue
		}

		// Freeze applies to a refresh too: a freeze window means "nothing
		// touches this stack right now", and a state rewrite mid-incident is
		// exactly what those windows exist to prevent.
		name, active, ferr := freezeActiveFor(freezeCfg, s.Ref(), now)
		// Fail closed, exactly as apply does: a window that cannot be
		// evaluated blocks rather than letting the refresh through.
		blockReason := ""
		switch {
		case ferr != nil:
			blockReason = "freeze evaluation failed: " + ferr.Error()
		case active:
			blockReason = fmt.Sprintf("in freeze window %q", name)
		}
		if blockReason != "" {
			ss.Status = summary.StatusBlocked
			ss.Error = blockReason
			ss.Gates = []summary.GateTrace{{Gate: "not_in_freeze", Outcome: "fail", Reason: blockReason}}
			ss.Source = sourceFreeze
			ss.Next = "wait for the freeze window to end, then comment `/reeve refresh`"
			if ferr != nil {
				// Waiting cannot clear a window that does not evaluate.
				ss.Next = "fix the freeze window in the config (`reeve lint` checks it), then comment `/reeve refresh`"
			}
			anyBlocked = true
			summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
			continue
		}

		// A dry run reads providers and writes nothing, so it needs no lock:
		// taking one would block a real apply for the duration of a read.
		acquired := true
		if !in.DryRun && in.Locks != nil {
			lock, ok, lerr := in.Locks.TryAcquire(ctx, s.Project, s.Name, corelocks.Holder{
				PR: in.PRNumber, CommitSHA: in.CommitSHA, RunID: runID, Actor: in.Actor,
			}, ttl)
			if errors.Is(lerr, corelocks.ErrHeldBySamePR) {
				// The store answered: another run of this PR holds the lock.
				// That is contention, not a storage failure, so it gets lock
				// guidance; the stack still fails, as before.
				failStack(&ss, redactor, sourceLock, fmt.Sprintf(
					"another run of PR #%d holds the lock on %s; refresh rewrites state and must not race it", in.PRNumber, s.Ref()),
					"wait for the other run of this PR to finish, then comment `/reeve refresh`")
				anyFailed = true
				summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
			if lerr != nil {
				// The backend error can quote configuration (endpoints, bucket
				// paths, credentials); it reaches the PR comment and the CI log,
				// so failStack redacts it where the summary is built.
				failStack(&ss, redactor, sourceLockStore, fmt.Sprintf("lock acquire: %v", lerr), nextLockStore)
				anyFailed = true
				summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
			acquired = ok
			if !ok {
				holder := 0
				if lock.Holder != nil {
					holder = lock.Holder.PR
				}
				ss.Status = summary.StatusBlocked
				ss.BlockedBy = holder
				msg := fmt.Sprintf("stack is locked by PR #%d; refresh rewrites state and must not race an apply", holder)
				if lock.Holder != nil {
					if reason := lockBlockedReason(lock); reason != "" {
						msg += " (" + reason + ")"
					}
				}
				ss.Error = msg
				ss.Gates = []summary.GateTrace{{Gate: "lock_acquirable", Outcome: "fail", Reason: ss.Error}}
				ss.Source = sourceLock
				ss.Next = "wait for the PR holding the lock to apply or unlock, then comment `/reeve refresh`"
				anyBlocked = true
				summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
		}

		if !pulumiLoginDone {
			if loginErr := PulumiLogin(ctx, in.Config, stateEnv, stateSecrets); loginErr != nil {
				failStack(&ss, redactor, sourceStateAuth, loginErr.Error(), nextStateAuth)
				anyFailed = true
				if acquired && !in.DryRun {
					releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "state login failed")
				}
				summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
				continue
			}
			pulumiLoginDone = true
		}
		// ModeApply: a refresh writes state, so it needs write credentials,
		// not the read-only preview role.
		authEnv, authSecrets, authCleanup, aerr := resolveAuthEnv(ctx, in.AuthConfig, credentialSource, s.Ref(), auth.ModeApply, LocalAuth{})
		if aerr != nil {
			failStack(&ss, redactor, sourceAuth, aerr.Error(), nextAuth)
			anyFailed = true
			if acquired && !in.DryRun {
				releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "auth resolve failed")
			}
			summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
			continue
		}
		authEnv = mergeEnv(stateEnv, authEnv)
		// Register only provider-marked secret VALUES: region and path
		// values stay readable in engine output.
		for v := range authSecrets {
			redactor.AddSecret(v)
		}
		for v := range stateSecrets {
			redactor.AddSecret(v)
		}

		var stopHeartbeat func()
		var cancelRefreshEngine context.CancelFunc
		var lostRefresh atomic.Pointer[string]
		refreshCtx := ctx
		if acquired && !in.DryRun && in.Locks != nil {
			// The refresh's engine gets its own cancellable context: a lost
			// lease aborts the refresh the same way it aborts an apply -
			// the heartbeat may not refresh it back into ownership.
			refreshCtx, cancelRefreshEngine = context.WithCancel(ctx)
			stopHeartbeat = in.Locks.StartHeartbeat(ctx, s.Project, s.Name, corelocks.Holder{
				PR: in.PRNumber, CommitSHA: in.CommitSHA, RunID: runID, Actor: in.Actor,
			}, ttl, func(reason string) {
				lostRefresh.Store(&reason)
				cancelRefreshEngine()
			})
		}
		res, rerr := in.Engine.Refresh(refreshCtx, s, iac.RefreshOpts{
			Cwd:         absJoin(in.RepoRoot, s.Path),
			Env:         authEnv,
			TimeoutSec:  ApplyTimeoutSec(in.Config),
			PreviewOnly: in.DryRun,
		})
		if stopHeartbeat != nil {
			stopHeartbeat()
			cancelRefreshEngine()
		}
		refreshLost := ""
		if p := lostRefresh.Load(); p != nil {
			refreshLost = *p
		}
		authCleanup()
		if !in.DryRun && in.Locks != nil {
			releaseLockOrLog(ctx, in.Locks, s.Project, s.Name, in.PRNumber, runID, ttl, "stack refresh complete")
		}

		ss.DurationMS = res.DurationMS
		ss.Counts = res.Counts
		ss.PlanSummary = redactor.Redact(res.Summary)
		ss.FullPlan = redactor.Redact(res.Output)
		switch {
		case refreshLost != "":
			// The lock was lost mid-refresh: state writes can no longer be
			// attributed to this run. Fail with what was observed; the lock
			// is not retaken.
			refreshLostMsg := fmt.Sprintf(
				"Refresh aborted on %s: lock lost at %s (%s). Engine interrupted; state may be partially refreshed. %s",
				s.Ref(), time.Now().UTC().Format(time.RFC3339), refreshLost, nextRefreshLockLost)
			failStack(&ss, redactor, sourceLock, refreshLostMsg, nextRefreshLockLost)
			anyFailed = true
		case rerr != nil:
			failStack(&ss, redactor, sourceEngine, rerr.Error(), nextEngine)
			anyFailed = true
		case res.Error != "":
			failStack(&ss, redactor, sourceEngine, res.Error, nextEngine)
			anyFailed = true
		case res.Counts.Total() == 0:
			ss.Status = summary.StatusNoOp
		default:
			ss.Status = summary.StatusPlanned
		}
		summaries = append(summaries, reportStack("refresh", ss, in.PRNumber, in.Actor, redactor))
	}

	dur := int(time.Since(start).Seconds())
	refreshIn := render.RefreshInput{
		RunNumber:   in.RunNumber,
		CommitSHA:   in.CommitSHA,
		DurationSec: dur,
		CIRunURL:    in.CIRunURL,
		DryRun:      in.DryRun,
		Stacks:      summaries,
		SortMode:    sortModeFor(in.Shared),
		StackView:   stackView(in.Shared),
	}
	body, trim := render.RefreshTrimmed(refreshIn)
	pctx, endTerminal := terminalContext(ctx)
	defer endTerminal()

	if in.VCS != nil && in.PRNumber > 0 {
		var cerr error
		if parts := render.RefreshParts(refreshIn, overflowFor(in.Shared), render.RefreshMarker); len(parts) > 0 {
			cerr = postBoard(pctx, in.VCS, in.PRNumber, "refresh", parts, render.RefreshMarker, summaries)
		} else {
			logTrimmed("refresh", summaries, trim)
			cerr = postSingleBoard(pctx, in.VCS, in.PRNumber, "refresh", body, render.RefreshMarker)
		}
		if cerr != nil {
			slog.Warn("refresh comment failed", "err", cerr, "pr", in.PRNumber)
		}
	}

	// A state rewrite is an operation on the operator's infrastructure
	// record; it belongs in the audit log even though it shipped no change.
	if in.AuditWriter != nil && !in.DryRun {
		outcome := "success"
		switch {
		case anyFailed:
			outcome = "failed"
		case anyBlocked:
			outcome = "blocked"
		}
		if err := in.AuditWriter.Write(pctx, audit.Entry{
			RunID:      runID,
			Op:         "refresh",
			StartedAt:  start.UTC().Format(time.RFC3339),
			FinishedAt: time.Now().UTC().Format(time.RFC3339),
			Actor:      in.Actor,
			PR:         in.PRNumber,
			CommitSHA:  in.CommitSHA,
			Repo:       in.RepoFull,
			RunURL:     in.CIRunURL,
			Outcome:    outcome,
			Stacks:     toAuditStacks(summaries),
			DurationMS: time.Since(start).Milliseconds(),
		}); err != nil {
			slog.Error("audit write failed - refresh already ran", "err", err, "run_id", runID)
		}
	}

	return &RefreshOutput{
		Stacks:      summaries,
		CommentBody: body,
		RunID:       runID,
		DurationSec: dur,
		Failed:      anyFailed,
		Blocked:     anyBlocked,
	}, nil
}

// sortModeFor resolves the comment sort mode from shared.yaml.
func sortModeFor(s *schemas.Shared) string {
	if s != nil && s.Comments.Sort != "" {
		return s.Comments.Sort
	}
	return "status_grouped"
}
