package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/audit"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/run"
	gh "github.com/reeveops/reeve/internal/vcs/github"
)

func newRefreshCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "refresh",
		Short: "Reconcile engine state with live infrastructure",
		Long: `Reconcile the engine's recorded state with what the providers actually
report (` + "`pulumi refresh`" + ` / ` + "`terraform apply -refresh-only`" + `).

This changes NO infrastructure. It changes reeve's - and your engine's -
record of it. A "delete" in the output means the resource was already gone
from the provider and has been dropped from state.

Use it when a plan looks wrong because state is stale: someone changed a
resource in the console, an apply died halfway, a resource was deleted out
of band. After a refresh, re-run ` + "`/reeve preview`" + ` and the diff is
against reality.

Gates: fork-PR policy, draft PRs, freeze windows, and per-stack locks are
enforced. Approvals, required checks, and preview freshness are not - those
gate a change set, and a refresh has none. Every stack is refreshed under
its own lock, and the run is written to the audit log.

Scope defaults to the stacks this PR's changed files map to. Use --all to
refresh every declared stack; state drifts for reasons that have nothing to
do with the PR.

Exit codes:
  0  every stack refreshed cleanly, or was blocked by a lock/freeze
  1  one or more stacks failed to refresh`,
		RunE: runRefresh,
	}
	addPreviewFlags(cmd)
	cmd.Flags().String("actor", "", "User triggering the refresh (default: $GITHUB_ACTOR)")
	cmd.Flags().Bool("dry-run", false,
		"Report what a refresh would reconcile and write no state. Takes no locks - it is a read.")
	cmd.Flags().Bool("all", false,
		"Refresh every declared stack instead of the ones this PR's changed files map to")
	return cmd
}

func runRefresh(cmd *cobra.Command, _ []string) (retErr error) {
	ctx := cmd.Context()

	local := flagBool(cmd, "local")
	pr := flagInt(cmd, "pr")
	// A failure before the refresh comment is posted writes a CI log line
	// and, in a PR run, a PR comment.
	rep := newFailureReporter(ctx, "refresh", pr)
	defer rep.report(&retErr)
	sha := flagStringOrEnv(cmd, "sha", "GITHUB_SHA")
	runNum := flagIntOrEnv(cmd, "run-number", "GITHUB_RUN_NUMBER")
	runAttempt, err := flagPositiveIntOrEnv(cmd, "run-attempt", "GITHUB_RUN_ATTEMPT")
	if err != nil {
		return err
	}
	runURL := flagStringOrEnv(cmd, "run-url", "")
	repoFull := flagStringOrEnv(cmd, "repo", "GITHUB_REPOSITORY")
	token := flagStringOrEnv(cmd, "token", "GITHUB_TOKEN")
	if token == "" {
		token = os.Getenv("REEVE_GITHUB_TOKEN")
	}
	actor := flagStringOrEnv(cmd, "actor", "GITHUB_ACTOR")
	rep.actor = actor
	if !local && (pr == 0 || repoFull == "" || token == "") {
		return fmt.Errorf("refresh requires --pr, --repo (or $GITHUB_REPOSITORY), and --token (or $GITHUB_TOKEN); use --local to refresh every declared stack")
	}

	// The client comes before config so a config error can still be
	// reported on the PR.
	var client *gh.Client
	if !local {
		parts := strings.SplitN(repoFull, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("invalid --repo %q: want owner/name", repoFull)
		}
		rep.at(stageVCS)
		client, err = gh.New(ctx, token, parts[0], parts[1])
		if err != nil {
			return err
		}
		rep.poster = client
	}

	rep.at(stageSetup)
	env, err := loadRunEnv(cmd)
	if err != nil {
		return err
	}
	cfg, root, store, engine, authReg := env.cfg, env.root, env.store, env.engine, env.authReg
	rep.shared = cfg.Shared

	lockStore := blocks.New(store)

	engineCfg := env.engineCfg

	in := run.RefreshInput{
		PRNumber:        pr,
		CommitSHA:       sha,
		ExpectedHeadSHA: os.Getenv("REEVE_EXPECTED_HEAD_SHA"),
		RunNumber:       runNum,
		RunAttempt:      runAttempt,
		CIRunURL:        runURL,
		RepoRoot:        root,
		RepoPath:        repoPathForRoot(root),
		RepoFull:        repoFull,
		Actor:           actor,
		Engine:          engine,
		Config:          engineCfg,
		Shared:          cfg.Shared,
		AuthConfig:      cfg.Auth,
		AuthRegistry:    authReg,
		Blob:            store,
		Locks:           lockStore,
		AuditWriter:     audit.NewWriter(store),
		DryRun:          flagBool(cmd, "dry-run"),
		All:             flagBool(cmd, "all"),
		Local:           local,
	}

	if client != nil {
		in.VCS = client
	}

	rep.at(stageRun)
	out, err := run.Refresh(ctx, in)
	if err != nil {
		return err
	}
	// Per-stack failures are already in the refresh comment and the log.
	rep.at(stageDelegated)
	if local || in.VCS == nil {
		fmt.Fprintln(cmd.OutOrStdout(), out.CommentBody)
	}
	if out.Failed {
		return fmt.Errorf("refresh failed for one or more stacks (run_id=%s)", out.RunID)
	}
	if out.Blocked {
		fmt.Fprintf(cmd.OutOrStdout(), "refresh blocked for one or more stacks (run_id=%s)\n", out.RunID)
		return nil
	}
	fmt.Fprintf(cmd.OutOrStdout(), "refresh complete (run_id=%s, %d stacks, %ds)\n",
		out.RunID, len(out.Stacks), out.DurationSec)
	return nil
}
