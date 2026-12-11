package run

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/blob/filesystem"
	"github.com/reeveops/reeve/internal/core/discovery"
	"github.com/reeveops/reeve/internal/vcs"
)

func TestZeroChecksOptIn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		config     bool
		flag       bool
		changed    []string
		listed     int // 0 means len(changed)
		wantAllow  bool
		wantIgnore bool
	}{
		{name: "unset", changed: []string{"projects/api/main.ts"}},
		{name: "config without config edits", config: true, changed: []string{"projects/api/main.ts"}, wantAllow: true},
		{name: "config with yaml edit", config: true, changed: []string{".reeve/shared.yaml"}, wantIgnore: true},
		{name: "config with yml edit", config: true, changed: []string{"projects/api/main.ts", ".reeve/shared.yml"}, wantIgnore: true},
		{name: "non-config file under .reeve", config: true, changed: []string{".reeve/README.md"}, wantAllow: true},
		{name: "flag with config edit", flag: true, changed: []string{".reeve/shared.yaml"}, wantAllow: true},
		{name: "flag and config with config edit", config: true, flag: true, changed: []string{".reeve/shared.yaml"}, wantAllow: true},
		{name: "config on a list at the GitHub cap", config: true, changed: []string{"projects/api/main.ts"}, listed: maxListedPRFiles, wantIgnore: true},
		{name: "config on a list one under the cap", config: true, changed: []string{"projects/api/main.ts"}, listed: maxListedPRFiles - 1, wantAllow: true},
		{name: "flag on a list at the GitHub cap", flag: true, changed: []string{"projects/api/main.ts"}, listed: maxListedPRFiles, wantAllow: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listed := tc.listed
			if listed == 0 {
				listed = len(tc.changed)
			}
			allow, note := zeroChecksOptIn(tc.config, tc.flag, tc.changed, listed)
			if allow != tc.wantAllow {
				t.Fatalf("allow = %v, want %v", allow, tc.wantAllow)
			}
			if (note != "") != tc.wantIgnore {
				t.Fatalf("note = %q, want ignored=%v", note, tc.wantIgnore)
			}
		})
	}
}

func TestApplyZeroChecksNoteKeepsReadFailureFirst(t *testing.T) {
	t.Parallel()
	const note = "preconditions.allow_zero_checks was not used"
	cases := []struct {
		name      string
		in        gateInputs
		wantFirst string
	}{
		{name: "checks denied", in: gateInputs{FailingChecks: []string{"no checks"}}, wantFirst: note},
		{name: "checks read failed", in: gateInputs{FailingChecks: []string{"checks could not be read"}, ChecksErr: errors.New("api down")}, wantFirst: "checks could not be read"},
		{name: "checks green", in: gateInputs{ChecksGreen: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gi := tc.in
			applyZeroChecksNote(&gi, note)
			first := ""
			if len(gi.FailingChecks) > 0 {
				first = gi.FailingChecks[0]
			}
			if first != tc.wantFirst {
				t.Fatalf("first failure = %q, want %q", first, tc.wantFirst)
			}
		})
	}
}

// zeroChecksVCS reports zero observed checks: the gate is green only when
// the caller opts in to zero checks.
type zeroChecksVCS struct {
	*bgVCS
	gotAllow bool
}

func (z *zeroChecksVCS) ChecksGreen(_ context.Context, sha string, opts vcs.ChecksGreenOpts) (bool, []string, error) {
	z.gotAllow = opts.AllowZeroChecks
	if opts.AllowZeroChecks {
		return true, nil, nil
	}
	return false, []string{"Required checks: no qualifying check runs found on " + sha + "."}, nil
}

// TestApplyIgnoresAllowZeroChecksFromConfigEditingPR pins the head-config
// rule: a PR that changes .reeve config cannot turn the zero-checks denial
// off for itself, and the refusal names why.
func TestApplyIgnoresAllowZeroChecksFromConfigEditingPR(t *testing.T) {
	cases := []struct {
		name      string
		changed   []string
		wantAllow bool
	}{
		{name: "PR leaves config alone", changed: []string{"projects/api/main.ts"}, wantAllow: true},
		{name: "PR edits shared.yaml", changed: []string{"projects/api/main.ts", ".reeve/shared.yaml"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store, err := filesystem.New(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			engine := &bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}}
			fv := &bgVCS{changed: tc.changed, headSHA: bgSHA}
			in := plainApplyInput(t, engine, fv, store)
			on := true
			in.Shared.Preconditions.RequireChecksPassing = &on
			in.Shared.Preconditions.AllowZeroChecks = &on
			zv := &zeroChecksVCS{bgVCS: fv}
			in.VCS = zv

			out, err := Apply(ctx, in)
			if err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if zv.gotAllow != tc.wantAllow {
				t.Fatalf("AllowZeroChecks passed to the adapter = %v, want %v", zv.gotAllow, tc.wantAllow)
			}
			if tc.wantAllow {
				if out.Blocked || len(engine.applied) != 1 {
					t.Fatalf("apply must pass the checks gate: blocked=%v applied=%v", out.Blocked, engine.applied)
				}
				return
			}
			if !out.Blocked || len(engine.applied) != 0 {
				t.Fatalf("apply must be denied: blocked=%v applied=%v", out.Blocked, engine.applied)
			}
			if !strings.Contains(fv.allComments(), "preconditions.allow_zero_checks was not used because this PR changes .reeve/shared.yaml") {
				t.Fatalf("PR comment must name the ignored setting:\n%s", fv.allComments())
			}
		})
	}
}
