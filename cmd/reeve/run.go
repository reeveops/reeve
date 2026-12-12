package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/run"
	gh "github.com/reeveops/reeve/internal/vcs/github"
)

var errInvalidMaxParallelStacks = errors.New("--max-parallel-stacks must be zero or positive")

func newRunCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "run", Short: "Execute preview or apply for the current PR context"}

	preview := &cobra.Command{
		Use:   "preview",
		Short: "Run preview for stacks touched by this PR",
		RunE:  runPreview,
	}
	addPreviewFlags(preview)
	preview.Flags().Bool("plan-requested", false,
		"Mark this plan as explicitly requested (e.g. a `/reeve plan` comment) rather than triggered by a new commit; the deployment timeline starts a new series for it")
	preview.Flags().Bool("refresh", false,
		"Reconcile state with live infrastructure before planning, so the diff is against reality rather than possibly-stale state")

	cmd.AddCommand(preview, newApplyCmd(), newRefreshCmd(), newReadyCmd(), newApprovedCmd(), newHelpCmd(), newExplainCmd())
	return cmd
}

func newPlanRunCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "plan-run",
		Short: "Run a real local preview and render its comment (alias for `run preview --local`)",
		RunE: func(c *cobra.Command, args []string) error {
			c.Flag("local").Value.Set("true")
			return runPreview(c, args)
		},
	}
	addPreviewFlags(cmd)
	return cmd
}

func newRenderCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "render",
		Short: "Render PR comment markdown to stdout (alias for `run preview --local`)",
		RunE: func(c *cobra.Command, args []string) error {
			c.Flag("local").Value.Set("true")
			return runPreview(c, args)
		},
	}
	addPreviewFlags(cmd)
	return cmd
}

func addPreviewFlags(cmd *cobra.Command) {
	// Every command that renders a PR board takes the comment flags, so the
	// rendering settings are overridable wherever they take effect.
	addCommentFlags(cmd)
	addApprovalFlags(cmd)
	cmd.Flags().Bool("local", false, "Run against real cloud with local artifacts; skip VCS interactions")
	cmd.Flags().StringSlice("local-auth", nil,
		"Declared auth provider names that replace same-scope bound providers in --local runs (e.g. --local-auth gcp-local)")
	cmd.Flags().Int("pr", 0, "PR number")
	cmd.Flags().String("sha", "", "Commit SHA (default: $GITHUB_SHA)")
	cmd.Flags().String("run-number", "", "CI run number (default: $GITHUB_RUN_NUMBER)")
	cmd.Flags().String("run-attempt", "", "CI run attempt (default: $GITHUB_RUN_ATTEMPT)")
	cmd.Flags().String("run-url", "", "CI run URL")
	cmd.Flags().String("repo", "", "owner/repo (default: $GITHUB_REPOSITORY)")
	cmd.Flags().String("token", "", "GitHub token (default: $GITHUB_TOKEN)")
	cmd.Flags().String("root", "", "Repo root (default: cwd)")
	cmd.Flags().Int("max-parallel-stacks", 0, "Maximum independent project previews to run at once (default: engine config, then 1)")
	cmd.Flags().Bool("force", false, "Re-run even if this commit was already applied (ignore the applied-state guard)")
}

func runPreview(cmd *cobra.Command, _ []string) (retErr error) {
	// Cancelled by SIGINT/SIGTERM via the root signal context (see main.go).
	ctx := cmd.Context()

	local := flagBool(cmd, "local")
	// A failure before the preview comment is posted writes a CI log line
	// and, in a PR run, a PR comment.
	rep := newFailureReporter(ctx, "preview", flagInt(cmd, "pr"))
	defer rep.report(&retErr)
	localAuth, _ := cmd.Flags().GetStringSlice("local-auth")
	if len(localAuth) > 0 && !local {
		return fmt.Errorf("--local-auth only applies to --local runs")
	}
	maxParallel := flagInt(cmd, "max-parallel-stacks")
	if maxParallel < 0 {
		return errInvalidMaxParallelStacks
	}
	pr := flagInt(cmd, "pr")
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
	if !local {
		rep.fallbackClient(cmd, token, repoFull)
	}

	rep.at(stageSetup)
	env, err := loadRunEnvWithoutStore(cmd)
	if err != nil {
		return err
	}
	rep.shared = env.cfg.Shared
	cfg, root, engine, authReg := env.cfg, env.root, env.engine, env.authReg
	engineCfg := env.engineCfg

	// OTEL is NOT built here for preview: run.Preview constructs it after
	// the pre-approval observability gate (a PR that modifies
	// observability.yaml must not get an OTLP exporter pointed at its own
	// collector). Annotation emitters only fire on apply/drift events, so
	// preview needs none.
	in := run.PreviewInput{
		PRNumber:                 pr,
		CommitSHA:                sha,
		ExpectedHeadSHA:          os.Getenv("REEVE_EXPECTED_HEAD_SHA"),
		RunNumber:                runNum,
		RunAttempt:               runAttempt,
		CIRunID:                  os.Getenv("GITHUB_RUN_ID"),
		CIRunURL:                 runURL,
		RepoRoot:                 root,
		RepoPath:                 repoPathForRoot(root),
		Engine:                   engine,
		Config:                   engineCfg,
		Shared:                   cfg.Shared,
		AuthConfig:               cfg.Auth,
		AuthRegistry:             authReg,
		Notifications:            cfg.Notifications,
		ChannelSourceFiles:       cfg.ChannelSourceFiles,
		Observability:            cfg.Observability,
		ObservabilitySourceFiles: cfg.ObservabilitySourceFiles,
		OpenBlob: func(openCtx context.Context) (blob.Store, error) {
			return openRunStore(openCtx, cfg.Shared.Bucket, root)
		},
		Local:              local,
		LocalAuthProviders: localAuth,
		Force:              flagBool(cmd, "force"),
		Refresh:            flagBool(cmd, "refresh"),
		PlanRequested:      flagBool(cmd, "plan-requested"),
		MaxParallelStacks:  maxParallel,
	}

	if !local {
		// Without a VCS client, Preview falls back to running EVERY declared
		// stack (no changed-file filtering). That is only correct in --local
		// mode, so a non-local run with missing VCS inputs must fail loudly
		// rather than silently planning every stack.
		switch {
		case repoFull == "":
			return fmt.Errorf("non-local preview requires --repo (or GITHUB_REPOSITORY); use --local to run all declared stacks")
		case token == "":
			return fmt.Errorf("non-local preview requires --token (or GITHUB_TOKEN/REEVE_GITHUB_TOKEN); use --local to run all declared stacks")
		case pr <= 0:
			return fmt.Errorf("non-local preview requires --pr > 0; use --local to run all declared stacks")
		}
		parts := strings.SplitN(repoFull, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return fmt.Errorf("invalid --repo %q: want owner/name", repoFull)
		}
		rep.at(stageVCS)
		ghStart := time.Now()
		client, err := gh.New(ctx, token, parts[0], parts[1], commentAuthorOptions(cmd, cfg.Shared)...)
		if err != nil {
			return err
		}
		slog.Debug("github client constructed", "repo", repoFull, "ms", time.Since(ghStart).Milliseconds())
		in.VCS = client
		in.Comments = client
		rep.poster = client
	}

	// A failed preview still returns its output: the PR comment and the
	// per-stack errors were already written, and the operator needs both the
	// rendered detail and a nonzero exit.
	// A run-level failure returns no output, and the reporter writes it to
	// both sinks. With output, the preview comment already carries it.
	rep.at(stageRun)
	out, err := run.Preview(ctx, in)
	if out == nil {
		return err
	}
	rep.at(stageDelegated)

	if local || !out.CommentPosted {
		// Print the rendered comment to stdout so operators can review.
		fmt.Fprintln(cmd.OutOrStdout(), out.CommentBody)
	} else {
		fmt.Fprintf(cmd.OutOrStdout(), "posted preview comment for PR #%d (run_id=%s, %d stacks, %d failed)\n",
			pr, out.RunID, len(out.Stacks), len(out.FailedStacks))
	}
	return err
}

func flagBool(cmd *cobra.Command, name string) bool {
	f := cmd.Flag(name)
	if f == nil {
		return false
	}
	v, _ := strconv.ParseBool(f.Value.String())
	return v
}

func flagInt(cmd *cobra.Command, name string) int {
	f := cmd.Flag(name)
	if f == nil {
		return 0
	}
	n, _ := strconv.Atoi(f.Value.String())
	return n
}

func flagStringOrDefault(cmd *cobra.Command, name, def string) string {
	f := cmd.Flag(name)
	if f == nil {
		return def
	}
	if v := f.Value.String(); v != "" {
		return v
	}
	return def
}

func flagStringOrEnv(cmd *cobra.Command, name, envKey string) string {
	if v := flagStringOrDefault(cmd, name, ""); v != "" {
		return v
	}
	if envKey != "" {
		return os.Getenv(envKey)
	}
	return ""
}

func flagIntOrEnv(cmd *cobra.Command, name, envKey string) int {
	if n := flagInt(cmd, name); n != 0 {
		return n
	}
	if envKey != "" {
		n, _ := strconv.Atoi(os.Getenv(envKey))
		return n
	}
	return 0
}

func flagPositiveIntOrEnv(cmd *cobra.Command, name, envKey string) (int, error) {
	raw, source := "", ""
	if cmd.Flags().Changed(name) {
		raw, source = cmd.Flag(name).Value.String(), "--"+name
	} else if envKey != "" {
		raw = os.Getenv(envKey)
		if raw != "" {
			source = "$" + envKey
		}
	}
	if source == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer, got %q", source, raw)
	}
	return n, nil
}
