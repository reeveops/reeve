package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/core/render"
	"github.com/reeveops/reeve/internal/run"
)

type fakeFailurePoster struct {
	bodies  []string
	markers []string
}

func (f *fakeFailurePoster) UpsertComment(_ context.Context, _ int, body, marker string) error {
	f.bodies = append(f.bodies, body)
	f.markers = append(f.markers, marker)
	return nil
}

// captureJSON runs fn with the default logger writing JSON and returns the
// records. It swaps the process-wide logger, so callers do not run in
// parallel.
func captureJSON(t *testing.T, fn func()) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, nil)))
	defer slog.SetDefault(prev)
	fn()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line is not JSON: %q", line)
		}
		out = append(out, rec)
	}
	return out
}

// A command failure writes one log line and one PR comment, with the same
// redacted reason and the stage's next step.
func TestFailureReporterWritesBothSinks(t *testing.T) {
	const secret = "ghp_" + "abcdefghijklmnopqrstuvwxyz0123456789AB"
	tests := []struct {
		name     string
		stage    string
		err      error
		wantSrc  string
		wantNext string
		wantMsg  string
		wantLvl  string
	}{
		{"config", stageConfig, fmt.Errorf("load config: bad key\nmore"), stageConfig, stageNext[stageConfig], "ready failed", "ERROR"},
		{"vcs with token in error", stageVCS, fmt.Errorf("get pr: 401 for token %s", secret), stageVCS, stageNext[stageVCS], "ready failed", "ERROR"},
		{"refusal carries its own next", stageRun,
			&run.RefusalError{Source: "not_draft_pr", Next: "mark the PR ready", Err: errors.New("PR is in draft")},
			"not_draft_pr", "mark the PR ready", "ready failed", "ERROR"},
		{"blocked refusal logs at warn", stageRun,
			&run.RefusalError{Source: "not_draft_pr", Next: "mark the PR ready", Blocked: true, Err: errors.New("PR is in draft")},
			"not_draft_pr", "mark the PR ready", "ready refused", "WARN"},
		{"pr head moved", stageRun, fmt.Errorf("wrap: %w", run.ErrPRHeadMismatch), "pr_head",
			"the PR head moved during the run. Wait for the preview of the new commit, then retry.", "ready refused", "WARN"},
		{"invalid expected head", stageRun, fmt.Errorf("wrap: %w", run.ErrExpectedPRHeadInvalid), "expected_head",
			run.NextExpectedHeadInvalid, "ready refused", "WARN"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poster := &fakeFailurePoster{}
			rep := newFailureReporter(context.Background(), "ready", 42)
			rep.poster = poster
			rep.actor = "carol"
			rep.at(tt.stage)
			err := tt.err
			recs := captureJSON(t, func() { rep.report(&err) })

			if len(recs) != 1 {
				t.Fatalf("log records = %v, want 1", recs)
			}
			rec := recs[0]
			if rec["msg"] != tt.wantMsg || rec["level"] != tt.wantLvl {
				t.Errorf("record msg/level = %v/%v", rec["msg"], rec["level"])
			}
			if rec["source"] != tt.wantSrc || rec["next"] != tt.wantNext || rec["pr"] != float64(42) {
				t.Errorf("record = %v", rec)
			}
			reason, _ := rec["reason"].(string)
			if lines := strings.Split(tt.err.Error(), "\n"); len(lines) > 1 && !strings.Contains(reason, lines[len(lines)-1]) {
				t.Errorf("reason %q dropped the last line of a multi-line error", reason)
			}
			if len(poster.bodies) != 1 {
				t.Fatalf("comments posted = %d, want 1", len(poster.bodies))
			}
			if poster.markers[0] != render.CommandFailureMarker("ready") {
				t.Errorf("marker = %q", poster.markers[0])
			}
			body := poster.bodies[0]
			if !strings.Contains(body, reason) || !strings.Contains(body, "**Next:** "+tt.wantNext) {
				t.Errorf("comment does not match the log line (reason %q):\n%s", reason, body)
			}
			if strings.Contains(reason, secret) || strings.Contains(body, secret) {
				t.Errorf("token leaked past the redactor")
			}
		})
	}
}

// Nothing is reported twice: a delegated stage, an already-reported
// refusal, or a nil error writes nothing.
func TestFailureReporterSkips(t *testing.T) {
	tests := []struct {
		name  string
		stage string
		err   error
	}{
		{"nil error", stageRun, nil},
		{"delegated", stageDelegated, errors.New("apply failed for 1 stack(s)")},
		{"already reported", stageRun, &run.RefusalError{Reported: true, Err: errors.New("break-glass malformed")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			poster := &fakeFailurePoster{}
			rep := newFailureReporter(context.Background(), "apply", 42)
			rep.poster = poster
			rep.at(tt.stage)
			err := tt.err
			recs := captureJSON(t, func() { rep.report(&err) })
			if len(recs) != 0 || len(poster.bodies) != 0 {
				t.Fatalf("reported anyway: logs=%v comments=%v", recs, poster.bodies)
			}
		})
	}
}

// Without a PR (a --local run) the failure still reaches the log.
func TestFailureReporterLogsWithoutPR(t *testing.T) {
	poster := &fakeFailurePoster{}
	rep := newFailureReporter(context.Background(), "preview", 0)
	rep.poster = poster
	rep.at(stageSetup)
	err := errors.New("load config: missing shared.yaml")
	recs := captureJSON(t, func() { rep.report(&err) })
	if len(recs) != 1 || len(poster.bodies) != 0 {
		t.Fatalf("logs=%v comments=%v, want one log line and no comment", recs, poster.bodies)
	}
}

// The final error line goes through the redactor and keeps cobra's
// "Error: " shape, which the action's unlock arm matches on.
func TestPrintErrorRedacts(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	printError(&buf, errors.New("auth failed: key AKIAABCDEFGHIJKLMNOP rejected"))
	got := buf.String()
	if !strings.HasPrefix(got, "Error: auth failed") {
		t.Errorf("output %q lost the Error: prefix", got)
	}
	if strings.Contains(got, "AKIAABCDEFGHIJKLMNOP") {
		t.Errorf("output %q leaked a key", got)
	}
}

type fakeCleaner struct {
	fakeFailurePoster
	prefixes []string
}

func (f *fakeCleaner) DeleteCommentsByMarkerPrefix(_ context.Context, _ int, prefix string, _ int) (int, error) {
	f.prefixes = append(f.prefixes, prefix)
	return 1, nil
}

// A successful run deletes the command's failure comment from an earlier
// run; a failed run does not.
func TestFailureReporterClearsOnSuccess(t *testing.T) {
	c := &fakeCleaner{}
	rep := newFailureReporter(context.Background(), "apply", 42)
	rep.poster = c
	var ok error
	rep.report(&ok)
	if len(c.prefixes) != 1 || c.prefixes[0] != "<!-- reeve:failure:apply" {
		t.Fatalf("delete prefixes = %v, want the apply failure marker", c.prefixes)
	}

	c2 := &fakeCleaner{}
	rep2 := newFailureReporter(context.Background(), "apply", 42)
	rep2.poster = c2
	fail := errors.New("boom")
	captureJSON(t, func() { rep2.report(&fail) })
	if len(c2.prefixes) != 0 {
		t.Fatalf("failed run deleted comments: %v", c2.prefixes)
	}
}

// A refusal the run already logged is not logged again; the comment is
// still posted.
func TestFailureReporterLoggedRefusalPostsOnly(t *testing.T) {
	poster := &fakeFailurePoster{}
	rep := newFailureReporter(context.Background(), "explain", 42)
	rep.poster = poster
	err := error(&run.RefusalError{Source: "stack_filter", Next: "pick a valid ref", Blocked: true, Logged: true, Err: errors.New("unknown stack")})
	recs := captureJSON(t, func() { rep.report(&err) })
	if len(recs) != 0 {
		t.Fatalf("log records = %v, want none", recs)
	}
	if len(poster.bodies) != 1 {
		t.Fatalf("comments posted = %d, want 1", len(poster.bodies))
	}
}
