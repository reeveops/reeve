package run

import (
	"context"
	"fmt"
	"testing"

	"github.com/reeveops/reeve/internal/blob/filesystem"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/config/schemas"
	"github.com/reeveops/reeve/internal/core/discovery"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
	"github.com/reeveops/reeve/internal/core/summary"
	"github.com/reeveops/reeve/internal/iac"
)

// gateInputChangingEngine changes the second stack's gate inputs during the
// first stack's apply. It dismisses the approvals, and another PR asks for
// the second stack's lock.
type gateInputChangingEngine struct {
	bgEngine
	vcs              *bgVCS
	locks            *blocks.Store
	workerHeldAtAPI  bool
	competitorQueued bool
}

func (e *gateInputChangingEngine) Apply(ctx context.Context, s discovery.Stack, opts iac.ApplyOpts) (iac.ApplyResult, error) {
	e.applied = append(e.applied, s.Ref())
	if s.Ref() == "api/prod" {
		l, _, err := e.locks.Get(ctx, "worker", "prod")
		if err != nil {
			return iac.ApplyResult{}, err
		}
		e.workerHeldAtAPI = l.Holder != nil && l.Holder.PR == 18
		e.vcs.approvalsList = nil
		_, acquired, err := e.locks.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 999, RunID: "competitor"}, 0)
		if err != nil {
			return iac.ApplyResult{}, fmt.Errorf("competitor acquire: %w", err)
		}
		e.competitorQueued = !acquired
	}
	return iac.ApplyResult{Counts: summary.Counts{Add: 1}}, nil
}

// TestApplyEvaluatesEveryGateBeforeTheFirstApply pins the two-phase apply:
// every target stack's gates run, and every passing stack's lock is taken,
// before the first engine call. A change that the first stack's apply makes
// to the second stack's gate inputs does not re-run the second stack's
// gates.
func TestApplyEvaluatesEveryGateBeforeTheFirstApply(t *testing.T) {
	store, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fv := &bgVCS{changed: []string{"projects/api/main.ts", "projects/worker/main.ts"}, headSHA: bgSHA}
	engine := &gateInputChangingEngine{
		bgEngine: bgEngine{enum: []discovery.Stack{
			{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"},
			{Project: "worker", Path: "projects/worker", Name: "prod", Env: "prod"},
		}},
		vcs: fv,
	}
	in := plainApplyInput(t, engine, fv, store)
	engine.locks = in.Locks
	in.Config = &schemas.Engine{Engine: schemas.EngineBody{
		Type: "pulumi",
		Stacks: []schemas.StackDecl{
			{Project: "api", Path: "projects/api", Stacks: []string{"prod"}},
			{Project: "worker", Path: "projects/worker", Stacks: []string{"prod"}},
		},
	}}
	if err := writeManifest(context.Background(), store, 18, "preview-2", []summary.StackSummary{
		{Project: "api", Stack: "prod", Env: "prod", Status: summary.StatusPlanned},
		{Project: "worker", Stack: "prod", Env: "prod", Status: summary.StatusPlanned},
	}, bgSHA); err != nil {
		t.Fatal(err)
	}

	out, err := Apply(context.Background(), in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !engine.workerHeldAtAPI {
		t.Fatal("worker/prod lock must be held by this PR before api/prod applies")
	}
	if !engine.competitorQueued {
		t.Fatal("another PR must queue behind worker/prod while api/prod applies")
	}
	if out.Blocked || out.Failed || len(engine.applied) != 2 || engine.applied[1] != "worker/prod" {
		t.Fatalf("worker/prod must apply on the gate result taken before api/prod applied: blocked=%v failed=%v applied=%v",
			out.Blocked, out.Failed, engine.applied)
	}
}
