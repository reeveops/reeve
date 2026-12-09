package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/blob/factory"
	"github.com/reeveops/reeve/internal/config"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/notify"
	"github.com/reeveops/reeve/internal/run"
	gh "github.com/reeveops/reeve/internal/vcs/github"
)

func newReadyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "ready",
		Short: "Mark a PR as ready for apply and notify Slack",
		RunE:  runReady,
	}
	cmd.Flags().Int("pr", 0, "PR number (required)")
	cmd.Flags().String("sha", "", "Commit SHA (default: $GITHUB_SHA)")
	cmd.Flags().String("run-url", "", "CI run URL")
	cmd.Flags().String("repo", "", "owner/repo (default: $GITHUB_REPOSITORY)")
	cmd.Flags().String("token", "", "GitHub token (default: $GITHUB_TOKEN)")
	cmd.Flags().String("root", "", "Repo root (default: cwd)")
	addApprovalFlags(cmd)
	_ = cmd.MarkFlagRequired("pr")
	return cmd
}

func runReady(cmd *cobra.Command, _ []string) (retErr error) {
	ctx := cmd.Context()

	pr := flagInt(cmd, "pr")
	// Every failure writes a CI log line and a PR comment with the reason
	// and next step.
	rep := newFailureReporter(ctx, "ready", pr)
	defer rep.report(&retErr)
	sha := flagStringOrEnv(cmd, "sha", "GITHUB_SHA")
	runURL := flagStringOrEnv(cmd, "run-url", "")
	repoFull := flagStringOrEnv(cmd, "repo", "GITHUB_REPOSITORY")
	token := flagStringOrEnv(cmd, "token", "GITHUB_TOKEN")
	if token == "" {
		token = os.Getenv("REEVE_GITHUB_TOKEN")
	}
	root := flagStringOrDefault(cmd, "root", "")
	if root == "" {
		root, _ = os.Getwd()
	}
	abs, _ := filepath.Abs(root)
	root = abs

	if repoFull == "" || token == "" {
		return fmt.Errorf("ready requires --repo (or $GITHUB_REPOSITORY) and --token (or $GITHUB_TOKEN)")
	}

	parts := strings.SplitN(repoFull, "/", 2)
	if len(parts) != 2 {
		return fmt.Errorf("invalid --repo %q (want owner/name)", repoFull)
	}
	rep.at(stageVCS)
	client, err := gh.New(ctx, token, parts[0], parts[1])
	if err != nil {
		return err
	}
	rep.poster = client

	rep.at(stageConfig)
	cfg, err := config.Load(root)
	if err != nil {
		return err
	}
	applyLogConfig(cfg.LogSettings())
	rep.shared = cfg.Shared
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := applyApprovalFlags(cmd, cfg.Shared); err != nil {
		return err
	}

	rep.at(stageBucket)
	store, err := factory.Open(ctx, cfg.Shared.Bucket, root)
	if err != nil {
		return err
	}

	rep.at(stageVCS)
	prMeta, err := client.GetPR(ctx, pr)
	if err != nil {
		return fmt.Errorf("get pr: %w", err)
	}
	expectedHead := os.Getenv("REEVE_EXPECTED_HEAD_SHA")
	if err := run.VerifyExpectedPRHead(prMeta, expectedHead); err != nil {
		return err
	}
	if expectedHead != "" {
		sha = expectedHead
	} else if prMeta.HeadSHA != "" {
		sha = prMeta.HeadSHA
	}

	planSucceeded := readyPlanSucceeded(ctx, store, pr, sha, cfg.Shared, cmd.ErrOrStderr())
	if !planSucceeded {
		fmt.Fprintf(cmd.OutOrStdout(), "no successful plan found for PR #%d at %s - skipping ready\n", pr, shortReadySHA(sha))
		return nil
	}

	channels, reason := run.BuildPRNotifyChannels(ctx, cfg.Notifications, cfg.ChannelSourceFiles, store, client, pr, repoPathForRoot(root))
	if reason != "" {
		fmt.Fprintf(cmd.ErrOrStderr(), "notify: channels suppressed (%s)\n", reason)
	}
	if err := run.NotifyPREvent(ctx, channels, notify.EventReady, run.PRNotifyInput{
		PR: pr, CommitSHA: sha, RunURL: runURL,
		PRTitle: prMeta.Title, PRAuthor: prMeta.Author,
	}); err != nil {
		fmt.Fprintf(cmd.ErrOrStderr(), "notify: %v\n", err)
	}

	comment := "<!-- reeve:ready -->\n:white_check_mark: **Plan complete.** Ready for approval."
	if err := client.UpsertComment(ctx, pr, comment, "<!-- reeve:ready -->"); err != nil {
		return fmt.Errorf("post comment: %w", err)
	}

	fmt.Fprintf(cmd.OutOrStdout(), "PR #%d marked ready\n", pr)
	return nil
}

func readyPlanSucceeded(ctx context.Context, store blob.Store, pr int, sha string, shared *schemas.Shared, errOut io.Writer) bool {
	succeeded, err := run.PlanSucceededForPR(ctx, store, pr, sha)
	if err != nil {
		detail := run.BuildRedactor(shared).Redact(err.Error())
		fmt.Fprintf(errOut, "preview history unavailable for PR #%d at %s; skipping ready notification: %s\n", pr, shortReadySHA(sha), detail)
		return false
	}
	return succeeded
}

func shortReadySHA(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}
