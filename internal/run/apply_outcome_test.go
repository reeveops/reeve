package run

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/blob/filesystem"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/approvals"
	"github.com/reeveops/reeve/internal/core/discovery"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
	"github.com/reeveops/reeve/internal/core/summary"
	"github.com/reeveops/reeve/internal/iac"
)

// failEngine is a fake applyEngine whose Apply fails for selected refs.
type failEngine struct {
	bgEngine
	failRefs map[string]string // ref → error message
}

func (f *failEngine) Apply(ctx context.Context, s discovery.Stack, opts iac.ApplyOpts) (iac.ApplyResult, error) {
	f.applied = append(f.applied, s.Ref())
	if msg, ok := f.failRefs[s.Ref()]; ok {
		return iac.ApplyResult{}, errors.New(msg)
	}
	return iac.ApplyResult{Counts: summary.Counts{Add: 1}}, nil
}

// plainShared builds a non-break-glass shared config whose approvals gate is
// satisfiable by one review (the fixture VCS supplies it).
func plainShared() *schemas.Shared {
	one := 1
	return &schemas.Shared{
		Bucket: schemas.BucketConfig{Type: "filesystem"},
		Approvals: schemas.ApprovalsYAML{
			Default: schemas.ApprovalRuleYAML{RequiredApprovals: &one},
		},
	}
}

// plainApplyInput wires a gates-green, non-break-glass apply fixture.
func plainApplyInput(t *testing.T, engine applyEngine, fv *bgVCS, store blob.Store) ApplyInput {
	t.Helper()
	in := bgApplyInput(t, &bgEngine{}, fv, plainShared(), store)
	in.Engine = engine
	in.BreakGlass = nil
	fv.repoPrivate = true // one unlisted review only gates a private repo
	fv.approvalsList = []approvals.Approval{
		{Source: "pr_review", Approver: "reviewer", CommitSHA: bgSHA, Pinned: true},
	}
	return in
}

func TestApplyFailedStackSetsFailedOutput(t *testing.T) {
	ctx := context.Background()
	engine := &failEngine{
		bgEngine: bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}},
		failRefs: map[string]string{"api/prod": "pulumi up exploded"},
	}
	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	store, _ := filesystem.New(t.TempDir())
	in := plainApplyInput(t, engine, fv, store)

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Failed {
		t.Fatalf("engine failure must set Failed: %+v", out)
	}
	if len(out.FailedStacks) != 1 || out.FailedStacks[0] != "api/prod" {
		t.Fatalf("FailedStacks = %v, want [api/prod]", out.FailedStacks)
	}
	if out.Blocked {
		t.Fatalf("failure is not blocked: %+v", out)
	}

	// A failed apply leaves its lock HELD with the reason: a lock held by
	// an apply never lapses on its own - released only by a successful
	// apply or an explicit unlock.
	l, _, err := in.Locks.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || !l.Holder.HoldStarted {
		t.Fatalf("the failed stack's lock must stay held: %+v", l.Holder)
	}
	if l.Holder.Outcome != "failed" {
		t.Fatalf("hold outcome = %q, want failed: %+v", l.Holder.Outcome, l.Holder)
	}
	if l.Holder.RunURL == "" || l.Holder.AuditKey == "" || l.Holder.RecordedAt == "" {
		t.Fatalf("the hold must carry the run URL, the audit key, and a timestamp: %+v", l.Holder)
	}
	if !strings.Contains(l.Holder.AuditKey, "apply-7-abc1234def5678") {
		t.Fatalf("audit key must name this run: %+v", l.Holder)
	}

	// The failure notice reaches the PR.
	if !strings.Contains(fv.allComments(), "STILL HELD") {
		t.Fatalf("the PR must carry the held-lock notice: %s", fv.allComments())
	}

	// Audit records the failed outcome.
	e := readAuditEntry(t, store)
	if e.Outcome != "failed" {
		t.Fatalf("audit outcome = %q, want failed", e.Outcome)
	}
}

func TestApplyRedactsFailingCheckNamesInGateAndComment(t *testing.T) {
	ctx := context.Background()
	engine := &failEngine{bgEngine: bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}}}
	secret := "ghp_" + strings.Repeat("A", 36)
	fv := &bgVCS{
		changed:       []string{"projects/api/main.ts"},
		headSHA:       bgSHA,
		failingChecks: []string{"credential-scan/" + secret + " failed"},
	}
	store, _ := filesystem.New(t.TempDir())
	in := plainApplyInput(t, engine, fv, store)
	requireChecks := true
	in.Shared.Preconditions.RequireChecksPassing = &requireChecks

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked || len(engine.applied) != 0 {
		t.Fatalf("failing checks must block before apply: output=%+v applied=%v", out, engine.applied)
	}
	var gateReason string
	for _, g := range out.Stacks[0].Gates {
		if g.Gate == "checks_green" {
			gateReason = g.Reason
		}
	}
	for sink, text := range map[string]string{
		"gate reason":            gateReason,
		"returned apply comment": out.CommentBody,
		"posted apply comment":   fv.allComments(),
	} {
		if strings.Contains(text, secret) {
			t.Fatalf("credential-shaped check name leaked into %s: %s", sink, text)
		}
		if !strings.Contains(text, "credential-scan/[redacted] failed") {
			t.Fatalf("%s lost the masked check detail: %s", sink, text)
		}
	}
}

func TestApplyCleanRunNotFailed(t *testing.T) {
	ctx := context.Background()
	engine := &failEngine{
		bgEngine: bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}},
	}
	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	store, _ := filesystem.New(t.TempDir())
	in := plainApplyInput(t, engine, fv, store)

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if out.Failed || out.Blocked || len(out.FailedStacks) != 0 {
		t.Fatalf("clean run must not be failed/blocked: %+v", out)
	}
	e := readAuditEntry(t, store)
	if e.Outcome != "success" {
		t.Fatalf("audit outcome = %q, want success", e.Outcome)
	}
}

func TestApplyLoadsPreviewManifestOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	engine := &failEngine{bgEngine: bgEngine{enum: []discovery.Stack{
		{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"},
		{Project: "worker", Path: "projects/worker", Name: "prod", Env: "prod"},
	}}}
	fv := &bgVCS{
		changed: []string{"projects/api/main.ts", "projects/worker/main.ts"},
		headSHA: bgSHA,
	}
	base, _ := filesystem.New(t.TempDir())
	store := &previewListCounter{Store: base, lists: map[string]int{}}
	in := plainApplyInput(t, engine, fv, store)
	in.Config.Engine.Stacks = []schemas.StackDecl{
		{Project: "api", Path: "projects/api", Stacks: []string{"prod"}},
		{Project: "worker", Path: "projects/worker", Stacks: []string{"prod"}},
	}
	if err := writeManifest(ctx, store, 18, "preview-2", []summary.StackSummary{
		{Project: "api", Stack: "prod", Status: summary.StatusPlanned},
		{Project: "worker", Stack: "prod", Status: summary.StatusPlanned},
	}, bgSHA); err != nil {
		t.Fatal(err)
	}

	if _, err := Apply(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := store.lists["runs/pr-18/"]; got != 1 {
		t.Fatalf("apply manifest list calls = %d, want 1", got)
	}
}

// TestApplySamePRActiveHolderBlockedWithExpiry: an actively acquired holder
// from another run of the same PR blocks this run (not queued, not applied)
// and the refusal names the holder run and its lease expiry.
func TestApplySamePRActiveHolderBlockedWithExpiry(t *testing.T) {
	ctx := context.Background()
	engine := &failEngine{
		bgEngine: bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}},
	}
	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	store, _ := filesystem.New(t.TempDir())
	in := plainApplyInput(t, engine, fv, store)

	// Another live run of the same PR holds the stack lock.
	seeded, ok, err := in.Locks.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 18, RunID: "other-run"}, time.Hour)
	if err != nil || !ok {
		t.Fatalf("seed: ok=%v err=%v", ok, err)
	}

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked || out.Failed {
		t.Fatalf("same-PR active holder must block, not fail: %+v", out)
	}
	if len(engine.applied) != 0 {
		t.Fatalf("engine must not run: %v", engine.applied)
	}
	var msg string
	for _, s := range out.Stacks {
		if s.Ref() == "api/prod" {
			msg = s.Error
		}
	}
	for _, want := range []string{"other-run", seeded.Holder.ExpiresAt} {
		if !strings.Contains(msg, want) {
			t.Fatalf("blocked message %q missing %q", msg, want)
		}
	}
}
