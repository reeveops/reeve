package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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
	fallback func() (failurePoster, error)
}

// fallbackClient lets report build a GitHub client when the command fails
// before it has one. The command's own client needs the loaded config to
// know which comments are reeve's; this one has none, so the comment author
// comes from --comment-author or the token. If neither resolves, the
// client refuses the upsert and only the log line is written.
func (r *failureReporter) fallbackClient(cmd *cobra.Command, token, repoFull string) {
	r.fallback = func() (failurePoster, error) {
		parts := strings.SplitN(repoFull, "/", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, fmt.Errorf("invalid --repo %q: want owner/name", repoFull)
		}
		client, err := gh.New(r.ctx, token, parts[0], parts[1], commentAuthorOptions(cmd, nil)...)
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

// report writes *errp to both sinks. It is a no-op for a nil error, for
// the delegated stage, and for an error the run already reported.
func (r *failureReporter) report(errp *error) {
	if errp == nil || *errp == nil || r.stage == stageDelegated || run.AlreadyReported(*errp) {
		return
	}
	err := *errp
	red := run.BuildRedactor(r.shared)
	source, next := r.stage, stageNext[r.stage]
	var re *run.RefusalError
	if errors.As(err, &re) {
		if re.Source != "" {
			source = re.Source
		}
		if re.Next != "" {
			next = re.Next
		}
	}
	if errors.Is(err, run.ErrPRHeadMismatch) || errors.Is(err, run.ErrExpectedPRHeadInvalid) {
		source, next = "pr_head", "the PR head moved during the run; wait for the preview of the new commit, then retry"
	}
	reason := firstLine(red.Redact(err.Error()))
	next = red.Redact(next)
	attrs := []any{"op", r.op, "pr", r.pr, "source", source, "reason", reason, "next", next}
	if r.actor != "" {
		attrs = append(attrs, "actor", red.Redact(r.actor))
	}
	slog.Error(r.op+" failed", attrs...)
	if r.pr <= 0 {
		return
	}
	if r.poster == nil && r.fallback != nil {
		p, ferr := r.fallback()
		if ferr != nil {
			slog.Warn("no GitHub client for the failure comment; the CI log line above has the reason",
				"op", r.op, "pr", r.pr, "err", firstLine(red.Redact(ferr.Error())))
			return
		}
		r.poster = p
	}
	if r.poster == nil {
		return
	}
	// Post on a detached, short deadline: a cancelled run must still say why.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 10*time.Second)
	defer cancel()
	body := render.CommandFailure(r.op, reason, next)
	if cerr := r.poster.UpsertComment(ctx, r.pr, body, render.CommandFailureMarker(r.op)); cerr != nil {
		slog.Warn("posting failure comment failed; the CI log line above has the reason",
			"op", r.op, "pr", r.pr, "err", firstLine(red.Redact(cerr.Error())))
	}
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return s
}
