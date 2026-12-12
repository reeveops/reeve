package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/run"
	gh "github.com/reeveops/reeve/internal/vcs/github"
)

// Stages of a PR-triggered command. Each stage has one next step, so a
// failure says what to do without the caller restating it at every return.
const (
	stageInputs     = "inputs"
	stageVCS        = "vcs"
	stageConfig     = "config"
	stageBucket     = "bucket"
	stageEngine     = "engine"
	stageSetup      = "setup" // config, bucket and engine, loaded together
	stageBreakGlass = "break_glass"
	stageRun        = "run"
	stageDelegated  = "delegated" // the run reports its own failures
)

var stageNext = map[string]string{
	stageInputs:     "check the workflow passes --pr, --repo and --token (the reeve action sets them)",
	stageVCS:        "check the GitHub token can read and comment on this PR, then retry",
	stageConfig:     "fix the config error (`reeve lint` reports it) and push",
	stageBucket:     "check the bucket in .reeve/shared.yaml and the runner's storage credentials, then retry",
	stageEngine:     "check the engine settings in .reeve/ config (`reeve lint` reports them), then retry",
	stageSetup:      "fix the config or bucket error above (`reeve lint` reports config errors), then retry",
	stageRun:        "fix the error above, then retry the command",
	stageBreakGlass: "comment `/reeve breakglass \"<justification>\" apply` (see docs/break-glass.md)",
}

// failurePoster is the one VCS method the reporter needs.
type failurePoster interface {
	UpsertComment(ctx context.Context, number int, body, marker string) error
}

// failureCleaner removes the command's failure comment once a later run of
// the command succeeds. The GitHub client implements it.
type failureCleaner interface {
	DeleteCommentsByMarkerPrefix(ctx context.Context, number int, prefix string, keepThrough int) (int, error)
}

// failureReporter writes a PR-triggered command's failure to both sinks:
// one structured CI log line and one PR comment, with the same redacted
// reason and next step. Commands create it first and defer report; they
// move it through stages as they go, and set poster once a client exists.
type failureReporter struct {
	ctx    context.Context
	op     string
	pr     int
	actor  string
	stage  string
	poster failurePoster
	shared *schemas.Shared
	// fallback builds a client for a failure that happens before the
	// command's own client exists, such as a config error. See
	// fallbackClient.
	fallback func(ctx context.Context) (failurePoster, error)
}

// fallbackClient lets report build a GitHub client when the command fails
// before it has one. It reads --repo and --token when report runs, so a
// failure in input validation is covered too. The comment author comes from
// --comment-author, comments.author when config loaded (r.shared), or the
// token. If none resolves, the client refuses the upsert and only the log
// line is written.
func (r *failureReporter) fallbackClient(cmd *cobra.Command) {
	r.fallback = func(ctx context.Context) (failurePoster, error) {
		repoFull := flagStringOrEnv(cmd, "repo", "GITHUB_REPOSITORY")
		token := flagStringOrEnv(cmd, "token", "GITHUB_TOKEN")
		if token == "" {
			token = os.Getenv("REEVE_GITHUB_TOKEN")
		}
		if token == "" {
			return nil, errors.New("no GitHub token (--token or $GITHUB_TOKEN)")
		}
		parts := strings.SplitN(repoFull, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, fmt.Errorf("invalid --repo %q: want owner/name", repoFull)
		}
		client, err := gh.New(ctx, token, parts[0], parts[1], commentAuthorOptions(cmd, r.shared)...)
		if err != nil {
			return nil, err
		}
		return client, nil
	}
}

func newFailureReporter(ctx context.Context, op string, pr int) *failureReporter {
	return &failureReporter{ctx: ctx, op: op, pr: pr, stage: stageInputs}
}

// at records the step the command is about to run; a failure from here on
// is reported with that step's next step.
func (r *failureReporter) at(stage string) {
	r.stage = stage
}

// report writes *errp to both sinks. On success it removes the command's
// failure comment from an earlier run, so the PR does not show a failure
// next to a successful result. It writes nothing for the delegated stage or
// for an error the run already reported.
func (r *failureReporter) report(errp *error) {
	if errp != nil && *errp == nil {
		r.clearFailure()
		return
	}
	if errp == nil || r.stage == stageDelegated || run.AlreadyReported(*errp) {
		return
	}
	err := *errp
	red := run.BuildRedactor(r.shared)
	source, next := r.stage, stageNext[r.stage]
	blocked, logged := false, false
	var re *run.RefusalError
	if errors.As(err, &re) {
		blocked, logged = re.Blocked, re.Logged
		if re.Source != "" {
			source = re.Source
		}
		if re.Next != "" {
			next = re.Next
		}
	}
	switch {
	case errors.Is(err, run.ErrExpectedPRHeadInvalid):
		source, next, blocked = "expected_head", run.NextExpectedHeadInvalid, true
	case errors.Is(err, run.ErrPRHeadMismatch):
		source, next, blocked = "pr_head", "the PR head moved during the run. Wait for the preview of the new commit, then retry.", true
	}
	reason := render.OneLine(red.Redact(err.Error()), render.MaxReasonLen)
	next = red.Redact(next)
	attrs := []any{"op", r.op, "pr", r.pr, "source", source, "reason", reason, "next", next}
	if r.actor != "" {
		attrs = append(attrs, "actor", red.Redact(r.actor))
	}
	// A refusal (policy stopped the run) logs at Warn; an operational
	// failure logs at Error.
	switch {
	case logged:
		// The run already logged this refusal; post the comment only.
	case blocked:
		slog.Warn(r.op+" refused", attrs...)
	default:
		slog.Error(r.op+" failed", attrs...)
	}
	if r.pr <= 0 {
		return
	}
	// Build the client and post on a detached, short deadline: a cancelled
	// run must still say why.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 10*time.Second)
	defer cancel()
	if r.poster == nil && r.fallback != nil {
		p, ferr := r.fallback(ctx)
		if ferr != nil {
			slog.Warn("no GitHub client for the failure comment; the CI log line above has the reason",
				"op", r.op, "pr", r.pr, "err", render.OneLine(red.Redact(ferr.Error()), render.MaxReasonLen))
			return
		}
		r.poster = p
	}
	if r.poster == nil {
		return
	}
	body := render.CommandFailure(r.op, reason, next)
	if cerr := r.poster.UpsertComment(ctx, r.pr, body, render.CommandFailureMarker(r.op)); cerr != nil {
		slog.Warn("posting failure comment failed; the CI log line above has the reason",
			"op", r.op, "pr", r.pr, "err", render.OneLine(red.Redact(cerr.Error()), render.MaxReasonLen))
	}
}

// clearFailure deletes the command's failure comment after a successful
// run. It uses the command's own client only: a success always has one.
func (r *failureReporter) clearFailure() {
	c, ok := r.poster.(failureCleaner)
	if r.pr <= 0 || !ok {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 10*time.Second)
	defer cancel()
	// The prefix without " -->" matches this command's marker only:
	// "reeve:failure:apply" does not match "reeve:failure:approved".
	prefix := strings.TrimSuffix(render.CommandFailureMarker(r.op), " -->")
	if _, err := c.DeleteCommentsByMarkerPrefix(ctx, r.pr, prefix, 0); err != nil {
		red := run.BuildRedactor(r.shared)
		slog.Warn("removing the earlier failure comment failed",
			"op", r.op, "pr", r.pr, "err", render.OneLine(red.Redact(err.Error()), render.MaxReasonLen))
	}
}
