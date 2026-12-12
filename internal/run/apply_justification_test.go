package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/blob/filesystem"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/breakglass"
	"github.com/reeveops/reeve/internal/core/render"
)

// failingPostVCS is a bgVCS whose PostComment fails.
type failingPostVCS struct{ *bgVCS }

func (f failingPostVCS) PostComment(context.Context, int, string) error {
	return errors.New("github is down")
}

// captureLog swaps the default slog logger for a JSON one writing to a
// buffer. Not parallel-safe: callers must not use t.Parallel.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// refusalLogLine returns the decoded "break-glass refused" log record.
func refusalLogLine(t *testing.T, buf *bytes.Buffer) map[string]any {
	t.Helper()
	for _, line := range strings.Split(buf.String(), "\n") {
		if !strings.Contains(line, `"break-glass refused"`) {
			continue
		}
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		return rec
	}
	t.Fatalf("no break-glass refused log line in:\n%s", buf.String())
	return nil
}

func intPtr(n int) *int { return &n }

func TestBreakGlassJustificationPolicy(t *testing.T) {
	cases := []struct {
		name          string
		justification string
		cfg           schemas.BreakGlassJustificationYAML
		req           func(*BreakGlassRequest)
		wantRule      string // "" means the run proceeds and applies
		wantMin       float64
		wantLen       float64
		wantPhrase    string
	}{
		{name: "default accepts a short honest reason", justification: "prod is down"},
		{name: "default refuses below 10", justification: "asap", wantRule: breakglass.RuleMinLength, wantMin: 10, wantLen: 4},
		{name: "whitespace-only stays refused", justification: "   ", wantRule: breakglass.RuleEmpty, wantMin: 10},
		{name: "config min_length 0 disables length", justification: "x", cfg: schemas.BreakGlassJustificationYAML{MinLength: intPtr(0)}},
		{name: "config min_length raises the bar", justification: "prod is down", cfg: schemas.BreakGlassJustificationYAML{MinLength: intPtr(20)},
			wantRule: breakglass.RuleMinLength, wantMin: 20, wantLen: 12},
		{name: "flag replaces config min_length", justification: "prod is down", cfg: schemas.BreakGlassJustificationYAML{MinLength: intPtr(30)},
			req: func(r *BreakGlassRequest) { r.MinLength = intPtr(12) }},
		{name: "banned default refuses a bare phrase", justification: "Because.", cfg: schemas.BreakGlassJustificationYAML{Banned: schemas.BannedJustifications{UseDefault: true}},
			wantRule: breakglass.RuleBanned, wantMin: 10, wantLen: 8, wantPhrase: "because"},
		{name: "banned default passes a real reason containing a phrase", justification: "urgent: LB target group is empty",
			cfg: schemas.BreakGlassJustificationYAML{Banned: schemas.BannedJustifications{UseDefault: true}}},
		{name: "flag replaces config banned list", justification: "rollback now",
			cfg:      schemas.BreakGlassJustificationYAML{Banned: schemas.BannedJustifications{Phrases: []string{"nope"}}},
			req:      func(r *BreakGlassRequest) { r.Banned = []string{"rollback now"} },
			wantRule: breakglass.RuleBanned, wantMin: 10, wantLen: 12, wantPhrase: "rollback now"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureLog(t)
			engine, fv := newBGFixture()
			store, _ := filesystem.New(t.TempDir())
			in := bgApplyInput(t, engine, fv, bgShared(&schemas.BreakGlassYAML{
				Authorized:    schemas.BreakGlassAuthorized{Anyone: true},
				Justification: tc.cfg,
			}), store)
			in.BreakGlass = &BreakGlassRequest{Justification: tc.justification}
			if tc.req != nil {
				tc.req(in.BreakGlass)
			}

			_, err := Apply(context.Background(), in)
			if tc.wantRule == "" {
				if err != nil {
					t.Fatalf("Apply: %v", err)
				}
				if len(engine.applied) != 1 {
					t.Fatalf("accepted justification must apply, got %v", engine.applied)
				}
				return
			}

			var jerr *breakglass.JustificationError
			if !errors.As(err, &jerr) || jerr.Rule != tc.wantRule {
				t.Fatalf("want JustificationError rule %s, got %v", tc.wantRule, err)
			}
			// Fail closed before anything runs.
			if len(engine.applied) != 0 || fv.getPRCalls != 0 {
				t.Fatalf("refusal must precede PR fetch and engine: applied=%v getPR=%d", engine.applied, fv.getPRCalls)
			}
			if keys, _ := store.List(context.Background(), "audit/"); len(keys) != 0 {
				t.Fatalf("refusal must not write audit entries: %v", keys)
			}
			if keys, _ := store.List(context.Background(), "locks/"); len(keys) != 0 {
				t.Fatalf("refusal must not touch locks: %v", keys)
			}
			// Both sinks were written here, so no other reporter posts it again.
			if !AlreadyReported(err) {
				t.Fatalf("delivered refusal must be marked Reported: %v", err)
			}
			// One PR comment carrying the same reason as the log.
			if len(fv.posted) != 1 || len(fv.comments) != 0 {
				t.Fatalf("want exactly one posted comment, got posted=%v upserts=%v", fv.posted, fv.comments)
			}
			if want := render.BreakGlassRefused(jerr.Error()); fv.posted[0] != want {
				t.Fatalf("comment mismatch:\n got %q\nwant %q", fv.posted[0], want)
			}
			rec := refusalLogLine(t, buf)
			if rec["level"] != "WARN" || rec["rule"] != tc.wantRule || rec["min_length"] != tc.wantMin ||
				rec["length"] != tc.wantLen || rec["banned_phrase"] != tc.wantPhrase || rec["reason"] != jerr.Error() {
				t.Fatalf("log line mismatch: %v (want reason %q)", rec, jerr.Error())
			}
		})
	}
}

func TestBreakGlassJustificationRefusalIsRedacted(t *testing.T) {
	buf := captureLog(t)
	engine, fv := newBGFixture()
	store, _ := filesystem.New(t.TempDir())
	token := "ghp_" + strings.Repeat("a", 36)
	in := bgApplyInput(t, engine, fv, bgShared(&schemas.BreakGlassYAML{
		Authorized: schemas.BreakGlassAuthorized{Anyone: true},
		Justification: schemas.BreakGlassJustificationYAML{
			MinLength: intPtr(100),
			Banned:    schemas.BannedJustifications{Phrases: []string{token}},
		},
	}), store)
	in.BreakGlass = &BreakGlassRequest{Justification: token}

	if _, err := Apply(context.Background(), in); err == nil {
		t.Fatal("want refusal")
	}
	if strings.Contains(buf.String(), token) {
		t.Fatalf("token leaked into the log:\n%s", buf.String())
	}
	if len(fv.posted) != 1 || strings.Contains(fv.posted[0], token) {
		t.Fatalf("token leaked into the comment: %v", fv.posted)
	}
}

// A banned phrase is quoted with %q, which turns a newline into a literal
// \n. The phrase must be redacted before it is quoted, or a secret split by
// a newline slips past the redactor's patterns.
func TestBreakGlassJustificationBannedPhraseWithNewlineIsRedacted(t *testing.T) {
	buf := captureLog(t)
	engine, fv := newBGFixture()
	store, _ := filesystem.New(t.TempDir())
	secret := strings.Repeat("Q", 40)
	phrase := "aws_secret_access_key=\n" + secret
	in := bgApplyInput(t, engine, fv, bgShared(&schemas.BreakGlassYAML{
		Authorized: schemas.BreakGlassAuthorized{Anyone: true},
		Justification: schemas.BreakGlassJustificationYAML{
			Banned: schemas.BannedJustifications{Phrases: []string{phrase}},
		},
	}), store)
	in.BreakGlass = &BreakGlassRequest{Justification: phrase}

	_, err := Apply(context.Background(), in)
	var jerr *breakglass.JustificationError
	if !errors.As(err, &jerr) || jerr.Rule != breakglass.RuleBanned {
		t.Fatalf("want banned refusal, got %v", err)
	}
	if strings.Contains(err.Error(), secret) {
		t.Fatalf("secret leaked into the returned error: %v", err)
	}
	if strings.Contains(buf.String(), secret) {
		t.Fatalf("secret leaked into the log:\n%s", buf.String())
	}
	if len(fv.posted) != 1 || strings.Contains(fv.posted[0], secret) {
		t.Fatalf("secret leaked into the comment: %v", fv.posted)
	}
}

func TestBreakGlassJustificationRefusalSurvivesCommentFailure(t *testing.T) {
	buf := captureLog(t)
	engine, fv := newBGFixture()
	store, _ := filesystem.New(t.TempDir())
	in := bgApplyInput(t, engine, fv, bgShared(&schemas.BreakGlassYAML{
		Authorized: schemas.BreakGlassAuthorized{Anyone: true},
	}), store)
	in.VCS = failingPostVCS{fv}
	in.BreakGlass = &BreakGlassRequest{Justification: "fix"}

	_, err := Apply(context.Background(), in)
	var jerr *breakglass.JustificationError
	if !errors.As(err, &jerr) {
		t.Fatalf("want refusal despite comment failure, got %v", err)
	}
	if len(engine.applied) != 0 {
		t.Fatal("nothing may be applied")
	}
	refusalLogLine(t, buf)
	if !strings.Contains(buf.String(), "posting break-glass refusal comment failed") {
		t.Fatalf("comment failure not logged:\n%s", buf.String())
	}
	// The comment did not land, so the refusal is not marked Reported and
	// Apply's deferred reporter retries it on the timeline comment.
	if AlreadyReported(err) {
		t.Fatal("undelivered refusal must not be marked Reported")
	}
	if len(fv.comments) == 0 {
		t.Fatal("deferred reporter must post the refusal when the direct post fails")
	}
}
