package run

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/blob/filesystem"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	"github.com/reeveops/reeve/internal/core/discovery"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
	"github.com/reeveops/reeve/internal/core/summary"
)

// seedQueuedStack installs holder pr holding api/prod and queues pr
// behind it, mirroring the FIFO the lock store maintains for PRs that
// arrive while another apply runs.
func seedQueuedStack(t *testing.T, s *blocks.Store, holderPR int, queued []int) {
	t.Helper()
	ctx := context.Background()
	const seedTTL = time.Hour
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: holderPR, RunID: "holder-run", Actor: "holder"}, seedTTL); err != nil || !ok {
		t.Fatalf("seed holder acquire: ok=%v err=%v", ok, err)
	}
	for _, pr := range queued {
		if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: pr, RunID: "next-run", Actor: "next"}, seedTTL); err != nil || ok {
			t.Fatalf("seed queue %d: ok=%v err=%v", pr, ok, err)
		}
	}
}

// applyQueueFixture builds a blocked-apply fixture over one stack whose
// lock is held by PR 501 with PR 19 waiting behind it.
func applyQueueFixture(t *testing.T, fv *bgVCS, approvalsGreen bool) (ApplyInput, *blocks.Store) {
	t.Helper()
	engine := &bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}}
	return queueFixtureEngine(t, engine, fv, approvalsGreen)
}

func queueFixtureEngine(t *testing.T, engine *bgEngine, fv *bgVCS, approvalsGreen bool) (ApplyInput, *blocks.Store) {
	t.Helper()
	blobStore, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ls := blocks.New(blobStore)
	seedQueuedStack(t, ls, 501, []int{19})
	in := plainApplyInput(t, engine, fv, blobStore)
	if !approvalsGreen {
		fv.approvalsList = nil // the approvals gate fails while queued
	}
	return in, ls
}

// TestGateBlockedPrLeavesQueue pins the FIFO hygiene fix: a PR whose apply
// queued for a held lock and then failed a NON-lock gate (approvals here)
// must not keep its queue entry. A ghost reservation would be promoted when
// the holder releases and would hold the lock for a run that can never
// pass its gates. The test asserts the denial AND the reason: the run is
// blocked, the queue entry is gone, and the gate-blocked comment carries
// the removal with the re-apply step; the PR that legitimately waits
// (PR 19) is promoted when the holder releases.
func TestGateBlockedPrLeavesQueue(t *testing.T) {
	ctx := context.Background()

	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	in, ls := applyQueueFixture(t, fv, false)

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked {
		t.Fatalf("gate-blocked run must be blocked: %+v", out)
	}
	var ss summary.StackSummary
	for _, s := range out.Stacks {
		if s.Ref() == "api/prod" {
			ss = s
		}
	}
	if ss.Status != summary.StatusBlocked {
		t.Fatalf("status = %q, want blocked", ss.Status)
	}

	// The queue entry today's run enqueued must be gone. This fixture has
	// exactly one PR-18 entry - the store refuses a second per PR, so no
	// earlier run can coexist here; cross-run sweeping is covered by
	// TestDequeueSweepsStaleRunEntries. PR 19 keeps its place.
	l, _, err := ls.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	var leftover18 []string
	for _, q := range l.Queue {
		if q.PR == 18 {
			leftover18 = append(leftover18, q.RunID)
		}
	}
	if len(leftover18) != 0 || l.Holder == nil || l.Holder.PR != 501 {
		t.Fatalf("queue after dequeue (leftover PR-18 entries: %v): holder=%+v queue=%+v", leftover18, l.Holder, l.Queue)
	}

	// The gate-blocked comment must say the queue entry was removed and
	// what to do next.
	if want := "Removed from the lock queue for api/prod; re-run `/reeve apply` once the gates pass."; !strings.Contains(fv.allComments(), want) {
		t.Fatalf("gate-blocked comment must carry the dequeue note:\nwant: %s\ncomments:\n%s", want, fv.allComments())
	}

	// The FIFO must still work for the PR that legitimately waits: when the
	// holder releases, the NEXT queued PR is promoted.
	if _, err := ls.Release(ctx, "api", "prod", 501, "holder-run", 0); err != nil {
		t.Fatalf("holder release: %v", err)
	}
	l, _, _ = ls.Get(ctx, "api", "prod")
	if l.Holder == nil || l.Holder.PR != 19 {
		t.Fatalf("next queued PR must be promoted on release: holder=%+v", l.Holder)
	}
}

// promoteOnQueueWriteStore simulates the holder releasing immediately after
// this run's queue CAS lands and before gate evaluation finishes. The release
// uses the inner store to avoid recursively entering the wrapper.
type promoteOnQueueWriteStore struct {
	blob.Store
	inner    blob.Store
	promoted bool
	err      error
}

func (s *promoteOnQueueWriteStore) PutIfMatch(ctx context.Context, key string, r io.Reader, ifMatch string) (*blob.Metadata, error) {
	md, err := s.Store.PutIfMatch(ctx, key, r, ifMatch)
	if err == nil && !s.promoted && key == "locks/api/prod.json" {
		s.promoted = true
		_, s.err = blocks.New(s.inner).Release(ctx, "api", "prod", 501, "holder-run", time.Hour)
	}
	return md, err
}

// TestGateDeniedRunPromotedDuringEvaluationLeavesLock is the deterministic
// promotion race: this run queues, the old holder releases before the approvals
// denial is handled, and the denied run is now an active promoted holder. Its
// own reservation must still be removed; the next legitimate PR takes the lock.
func TestGateDeniedRunPromotedDuringEvaluationLeavesLock(t *testing.T) {
	ctx := context.Background()
	inner, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ls := blocks.New(inner)
	seedQueuedStack(t, ls, 501, []int{19})
	store := &promoteOnQueueWriteStore{Store: inner, inner: inner}
	engine := &bgEngine{enum: []discovery.Stack{{Project: "api", Path: "projects/api", Name: "prod", Env: "prod"}}}
	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	in := plainApplyInput(t, engine, fv, store)
	fv.approvalsList = nil // deterministic non-lock denial after the queue write

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked {
		t.Fatalf("the approvals denial must block the run: %+v", out)
	}
	if !store.promoted || store.err != nil {
		t.Fatalf("fixture must promote the denied run during evaluation: promoted=%v err=%v", store.promoted, store.err)
	}
	var denied *summary.StackSummary
	for i := range out.Stacks {
		if out.Stacks[i].Ref() == "api/prod" {
			denied = &out.Stacks[i]
		}
	}
	if denied == nil || denied.Status != summary.StatusBlocked {
		t.Fatalf("api/prod must be the denied stack: %+v", out.Stacks)
	}
	approvalDenied := false
	for _, gate := range denied.Gates {
		if gate.Gate == "approvals" && gate.Outcome == "fail" && strings.TrimSpace(gate.Reason) != "" {
			approvalDenied = true
		}
	}
	if !approvalDenied {
		t.Fatalf("the test must assert the approvals denial and its reason: %+v", denied.Gates)
	}

	l, _, err := ls.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 19 || l.Holder.RunID != "next-run" {
		t.Fatalf("the denied run must release its promoted holder to PR 19: holder=%+v queue=%+v", l.Holder, l.Queue)
	}
	for _, q := range l.Queue {
		if q.PR == 18 && q.RunID == out.RunID {
			t.Fatalf("the denied run's queue entry survived: %+v", l.Queue)
		}
	}
	if want := "Removed from the lock queue for api/prod; re-run `/reeve apply` once the gates pass."; !strings.Contains(fv.allComments(), want) {
		t.Fatalf("the denied run must report removal and the next step %q:\n%s", want, fv.allComments())
	}
}

// TestLockBlockedPrStaysQueued is the control for the dequeue rule: blocked
// BY the lock (no other gate failing) is the deliberate queue-the-apply
// flow, so the queue entries stay and nothing announces a removal.
func TestLockBlockedPrStaysQueued(t *testing.T) {
	ctx := context.Background()

	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	in, ls := applyQueueFixture(t, fv, true)

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked {
		t.Fatalf("lock-blocked run must be blocked: %+v", out)
	}

	l, _, err := ls.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	var queued int
	for _, q := range l.Queue {
		if q.PR == 18 || q.PR == 19 {
			queued++
		}
	}
	var blockedStack summary.StackSummary
	for _, s := range out.Stacks {
		if s.Ref() == "api/prod" {
			blockedStack = s
		}
	}
	if queued != 2 || l.Holder == nil || l.Holder.PR != 501 {
		t.Fatalf("deliberate queue entries must stay: holder=%+v queue=%+v gates=%+v comments=%s", l.Holder, l.Queue, blockedStack.Gates, fv.allComments())
	}
	if strings.Contains(fv.allComments(), "Removed from the lock queue") {
		t.Fatalf("lock-blocked queue entries are deliberate; no removal note expected:\n%s", fv.allComments())
	}
}

// TestGateDeniedDequeueKeepsOtherRunEntries pins the store-level scope of the
// cleanup apply runs: UnlockRun removes only the current run's entry. An
// entry another run of the same PR left behind is untouched, as is any other
// PR's entry.
func TestGateDeniedDequeueKeepsOtherRunEntries(t *testing.T) {
	ctx := context.Background()
	_, ls := applyQueueFixture(t, &bgVCS{}, true)

	if _, ok, err := ls.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 18, RunID: "apply-1-older", Actor: "alice"}, time.Hour); err != nil || ok {
		t.Fatalf("seed earlier-run queue entry: ok=%v err=%v", ok, err)
	}
	if _, err := ls.UnlockRun(ctx, "api", "prod", 18, "apply-9", time.Hour); err != nil {
		t.Fatalf("UnlockRun: %v", err)
	}
	l, _, err := ls.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	var older, pr19 bool
	for _, q := range l.Queue {
		older = older || (q.PR == 18 && q.RunID == "apply-1-older")
		pr19 = pr19 || q.PR == 19
	}
	if !older {
		t.Fatalf("UnlockRun for apply-9 removed another run's entry: %+v", l.Queue)
	}
	if !pr19 {
		t.Fatalf("another PR's queue entry must survive: %+v", l.Queue)
	}
}

// TestQueuedPrRerunWaitsForLock pins the re-run of a queued PR. The apply
// reports the lock wait, as the first run did, and the PR keeps its place.
// The raw "already queued" error never reaches the comment.
func TestQueuedPrRerunWaitsForLock(t *testing.T) {
	ctx := context.Background()

	fv := &bgVCS{changed: []string{"projects/api/main.ts"}, headSHA: bgSHA}
	in, ls := applyQueueFixture(t, fv, true)
	if _, ok, err := ls.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 18, RunID: "first-run", Actor: "author"}, time.Hour); err != nil || ok {
		t.Fatalf("seed PR 18 in the queue: ok=%v err=%v", ok, err)
	}

	out, err := Apply(ctx, in)
	if err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !out.Blocked || out.Failed {
		t.Fatalf("re-run must be blocked by the lock, not failed: %+v", out)
	}
	if strings.Contains(fv.allComments(), "already queued") {
		t.Fatalf("raw queue error reached the PR comment:\n%s", fv.allComments())
	}
	l, _, err := ls.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Queue) != 2 || l.Queue[0].PR != 19 || l.Queue[1].PR != 18 {
		t.Fatalf("queue = %+v, want PR 19 then PR 18", l.Queue)
	}
}
