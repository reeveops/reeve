package locks

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/blob/filesystem"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
)

func newStore(t *testing.T, now time.Time) *Store {
	t.Helper()
	fs, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(fs)
	s.Now = func() time.Time { return now }
	return s
}

func TestAcquireReleaseFlow(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	l, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour)
	if err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	if l.Holder == nil || l.Holder.PR != 1 {
		t.Fatalf("lock not held by 1: %+v", l)
	}

	l, ok, err = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 2, RunID: "r2"}, time.Hour)
	if err != nil || ok {
		t.Fatalf("second acquire should queue: ok=%v err=%v", ok, err)
	}
	if len(l.Queue) != 1 {
		t.Fatalf("queue len: %d", len(l.Queue))
	}

	l, err = s.Release(ctx, "api", "prod", 1, "r1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 2 {
		t.Fatalf("expected pr 2 promoted: %+v", l.Holder)
	}
}

func TestListAllAndReapAll(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1}, time.Hour)
	_, _, _ = s.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 5}, time.Hour)

	got, err := s.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 locks listed, got %d", len(got))
	}

	// Advance time past TTL.
	s.Now = func() time.Time { return now.Add(2 * time.Hour) }
	n, err := s.ReapAll(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected 2 reaped, got %d", n)
	}
}

func TestConditionalWriteRetryOnRace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	// First attempt: two calls in sequence, each read/write independently.
	// Interleave them: both read free lock, both write - second should
	// get a precondition failure and retry.
	// Simulate by just calling TryAcquire twice; the second will observe
	// the first's write via re-read.
	_, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1}, time.Hour)
	if err != nil || !ok {
		t.Fatal(err)
	}
	_, ok, err = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 2}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("second acquire should have queued, not acquired")
	}
}

func TestTryAcquireSamePRDifferentRunRefused(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour); err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	l, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r2"}, time.Hour)
	if ok || !errors.Is(err, corelocks.ErrHeldBySamePR) {
		t.Fatalf("expected ErrHeldBySamePR, got ok=%v err=%v", ok, err)
	}
	if l.Holder == nil || l.Holder.RunID != "r1" {
		t.Fatalf("holder must stay r1: %+v", l.Holder)
	}
}

func TestReleaseByWrongRunKeepsHolder(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour); err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}
	if _, err := s.Release(ctx, "api", "prod", 1, "r2", time.Hour); !errors.Is(err, corelocks.ErrNotHolder) {
		t.Fatalf("expected ErrNotHolder, got %v", err)
	}
	l, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.RunID != "r1" {
		t.Fatalf("holder must survive wrong-run release: %+v", l.Holder)
	}
}

func TestUnlockPRAllSweepsHolderAndQueues(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	// PR 9 holds api/prod (run r9) and is queued behind PR 1 on worker/prod.
	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 9, RunID: "r9"}, time.Hour)
	_, _, _ = s.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour)
	_, _, _ = s.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 9, RunID: "r9"}, time.Hour)

	n, _, err := s.UnlockPRAll(ctx, 9, "r9", time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("expected 2 locks touched, got %d", n)
	}
	api, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if api.Holder != nil {
		t.Fatalf("api/prod should be free: %+v", api.Holder)
	}
	worker, _, err := s.Get(ctx, "worker", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if worker.Holder == nil || worker.Holder.PR != 1 {
		t.Fatalf("worker/prod holder must stay PR 1: %+v", worker.Holder)
	}
	if len(worker.Queue) != 0 {
		t.Fatalf("PR 9 must be gone from worker/prod queue: %+v", worker.Queue)
	}
}

func TestUnlockPRAllRunScopedKeepsOtherRunsHolder(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	// Another live run (r-live) of PR 9 holds api/prod; the finishing run
	// r-done must leave it alone but still clean its own queue entries.
	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 9, RunID: "r-live"}, time.Hour)

	if _, _, err := s.UnlockPRAll(ctx, 9, "r-done", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	l, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.RunID != "r-live" {
		t.Fatalf("live run's hold must survive the sweep: %+v", l.Holder)
	}
}

func TestUnlockPRRefusesActiveHolderWithoutForce(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 7, RunID: "r7"}, time.Hour)

	if _, err := s.UnlockPR(ctx, "api", "prod", 7, "", time.Hour, false); !errors.Is(err, ErrHolderActive) {
		t.Fatalf("expected ErrHolderActive, got %v", err)
	}
	l, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 7 {
		t.Fatalf("holder must be untouched after refusal: %+v", l.Holder)
	}

	// force clears it and promotes the queue.
	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 8, RunID: "r8"}, time.Hour)
	if _, err := s.UnlockPR(ctx, "api", "prod", 7, "", time.Hour, true); err != nil {
		t.Fatal(err)
	}
	l, _, err = s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 8 {
		t.Fatalf("force should clear PR 7 and promote PR 8: %+v", l.Holder)
	}
}

func TestUnlockPRAllSkipsActiveHolderButDequeues(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	// PR 7 actively holds api/prod and is queued behind PR 1 on worker/prod.
	_, _, _ = s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 7, RunID: "r7"}, time.Hour)
	_, _, _ = s.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour)
	_, _, _ = s.TryAcquire(ctx, "worker", "prod", corelocks.Holder{PR: 7, RunID: "r7"}, time.Hour)

	n, active, err := s.UnlockPRAll(ctx, 7, "", time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected 1 removal (worker queue), got %d", n)
	}
	if len(active) != 1 || active[0] != "api/prod" {
		t.Fatalf("expected api/prod reported active, got %v", active)
	}
	api, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if api.Holder == nil || api.Holder.PR != 7 {
		t.Fatalf("active holder must survive without force: %+v", api.Holder)
	}
	worker, _, err := s.Get(ctx, "worker", "prod")
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range worker.Queue {
		if q.PR == 7 {
			t.Fatal("PR 7 should be dequeued from worker/prod")
		}
	}

	// force sweeps the active holder too.
	n, active, err = s.UnlockPRAll(ctx, 7, "", time.Hour, true)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(active) != 0 {
		t.Fatalf("force: expected 1 removal 0 active, got %d/%v", n, active)
	}
}

func TestPromotedDeadReservationAdoptedByNextSamePRRun(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	// PR 9 holds; PR 1's run queues and exits (blocked runs don't wait).
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 9, RunID: "other"}, time.Hour); err != nil || !ok {
		t.Fatalf("seed holder: ok=%v err=%v", ok, err)
	}
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "dead"}, time.Hour); err != nil || ok {
		t.Fatalf("seed queue: ok=%v err=%v", ok, err)
	}
	// PR 9 releases → PR 1's dead run is promoted with a full-ttl lease.
	l, err := s.Release(ctx, "api", "prod", 9, "other", time.Hour)
	if err != nil || l.Holder == nil || !l.Holder.Promoted {
		t.Fatalf("release must promote PR 1 with Promoted marker: %+v err=%v", l.Holder, err)
	}

	// The next run of PR 1 adopts the reservation immediately - no 4h lockout.
	l, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "live"}, time.Hour)
	if err != nil || !ok {
		t.Fatalf("live run must adopt promoted reservation: ok=%v err=%v", ok, err)
	}
	if l.Holder == nil || l.Holder.RunID != "live" || l.Holder.Promoted {
		t.Fatalf("holder must be the live run with Promoted cleared: %+v", l.Holder)
	}

	// An actively acquired same-PR holder is still the double-apply guard.
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "concurrent"}, time.Hour); ok || !errors.Is(err, corelocks.ErrHeldBySamePR) {
		t.Fatalf("active same-PR holder must refuse: ok=%v err=%v", ok, err)
	}
}

// TestLockKeysAreSlugged pins that lock object keys are built from
// sanitised components. Project and stack names originate in the repo under
// review (Pulumi.yaml, stack filenames); plan artifacts already slug for
// the same reason, and lock keys did not.
func TestLockKeysAreSlugged(t *testing.T) {
	t.Parallel()
	s := New(nil)
	got := s.key("../../etc", "a/b")
	// Exactly two separators: locks/<project>/<stack>.json. Nothing from
	// the hostile names may add depth or escape.
	if strings.Contains(got, "..") || strings.Count(got, "/") != 2 {
		t.Fatalf("hostile names produced key %q", got)
	}
	if !strings.HasPrefix(got, "locks/") || !strings.HasSuffix(got, ".json") {
		t.Fatalf("key shape = %q", got)
	}
	// Names that differ only in a replaced rune must not share a lock.
	if s.key("api", "a/b") == s.key("api", "a_b") {
		t.Fatal("distinct stacks collapsed onto one lock object")
	}
	// Ordinary names stay readable.
	if s.key("api", "prod") != "locks/api/prod.json" {
		t.Fatalf("safe names should pass through: %q", s.key("api", "prod"))
	}
}

// TestWalkersUseLockContentNotTheKey pins why the slug no longer has to be
// idempotent: ListAll reads each lock's project/stack from the object's own
// content, so a key is only ever derived from real names. Parsing names
// back out of a key would re-slug them and address a different object.
func TestWalkersUseLockContentNotTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fs, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	st := New(fs)
	st.Now = func() time.Time { return time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC) }

	// A stack whose name needs transforming, so its key differs from its
	// name in a way that a key-parsing walker would get wrong.
	const project, stack = "api", "feature/x"
	if _, ok, err := st.TryAcquire(ctx, project, stack, corelocks.Holder{PR: 1, RunID: "r1"}, time.Hour); err != nil || !ok {
		t.Fatalf("acquire: ok=%v err=%v", ok, err)
	}

	all, err := st.ListAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("ListAll returned %d locks, want 1", len(all))
	}
	if all[0].Project != project || all[0].Stack != stack {
		t.Fatalf("walker reported %q/%q, want the real names %q/%q",
			all[0].Project, all[0].Stack, project, stack)
	}
}

// TestStartedHoldNeverExpires pins the maintainer decision: once the hold
// is started (MarkHeld), expiry frees nothing - a second PR is queued
// behind the held lock even when the lease has long aged out, and a
// heartbeat whose every refresh fails cannot free it either.
func TestStartedHoldNeverExpires(t *testing.T) {
	ctx := context.Background()
	fs, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := New(fs)
	const ttl = time.Hour

	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1", Actor: "alice"}, ttl); err != nil || !ok {
		t.Fatalf("first acquire: ok=%v err=%v", ok, err)
	}
	if err := s.MarkHeld(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}); err != nil {
		t.Fatalf("MarkHeld: %v", err)
	}

	// Time passes far past the lease.
	base := time.Now()
	s.Now = func() time.Time { return base.Add(48 * time.Hour) }

	// Heartbeat refreshes that ALL fail (the CAS store refuses) must not
	// free the lock either.
	failingBlob := &failingCASStore{Store: fs}
	failing := New(failingBlob)
	failing.Now = s.Now
	failing.MaxRetries = 1
	if err := failing.RefreshLease(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, ttl); err == nil {
		t.Fatal("expected the refresh to fail against an unhealthy CAS store")
	}
	l, _, err := s.Get(ctx, "api", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || !l.Holder.HoldStarted {
		t.Fatalf("the hold must survive the failed refresh: %+v", l.Holder)
	}

	// A second PR cannot acquire: it queues behind the held lock.
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 2, RunID: "r2", Actor: "bob"}, ttl); err != nil || ok {
		t.Fatalf("the second PR must queue behind the persistent hold, got ok=%v err=%v", ok, err)
	}
	l, _, _ = s.Get(ctx, "api", "prod")
	if l.Holder == nil || l.Holder.PR != 1 || len(l.Queue) != 1 || l.Queue[0].PR != 2 {
		t.Fatalf("holder and queue after the second attempt: holder=%+v queue=%+v", l.Holder, l.Queue)
	}

	// The reaper respects the hold too.
	l, evicted, err := s.Reap(ctx, "api", "prod", ttl)
	if err != nil || evicted {
		t.Fatalf("the reaper must not free a started hold: evicted=%v err=%v", evicted, err)
	}
	if l.Holder == nil || l.Holder.PR != 1 {
		t.Fatalf("the reaper must leave the held lock: %+v", l.Holder)
	}

	// Outcome recording also works on the stale lease store (the hold's
	// reason is written with the run's terminal state).
	if err := s.RecordOutcome(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1"}, "failed", "https://ci.example/run/1", "audit/2026/11/12/r1.json"); err != nil {
		t.Fatalf("RecordOutcome: %v", err)
	}
	l, _, _ = s.Get(ctx, "api", "prod")
	if l.Holder.Outcome != "failed" || l.Holder.RunURL == "" || l.Holder.AuditKey == "" {
		t.Fatalf("the recorded outcome must persist: %+v", l.Holder)
	}

	// The holder PR owns its hold: its next run takes it over to fix the
	// stack. The hold and the recorded outcome stay in place.
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1-retry", Actor: "alice"}, ttl); err != nil || !ok {
		t.Fatalf("the holder PR's retry must take over its hold, got ok=%v err=%v", ok, err)
	}
	l, _, _ = s.Get(ctx, "api", "prod")
	if l.Holder == nil || l.Holder.RunID != "r1-retry" || !l.Holder.HoldStarted || l.Holder.Outcome != "failed" {
		t.Fatalf("the takeover must keep the started hold and its record: %+v", l.Holder)
	}
	if len(l.Queue) != 1 || l.Queue[0].PR != 2 {
		t.Fatalf("the takeover must not touch the other PR's queue slot: %+v", l.Queue)
	}

	// A second run of the PR while the retry's lease is live is refused.
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1-third"}, ttl); ok || !errors.Is(err, corelocks.ErrHeldBySamePR) {
		t.Fatalf("a concurrent run of the PR must be refused, got ok=%v err=%v", ok, err)
	}

	// The retry stops before applying: the hold is kept, not released.
	if _, err := s.Release(ctx, "api", "prod", 1, "r1-retry", ttl); !errors.Is(err, corelocks.ErrHoldKept) {
		t.Fatalf("release of a started hold must keep it, got %v", err)
	}
	l, _, _ = s.Get(ctx, "api", "prod")
	if l.Holder == nil || l.Holder.PR != 1 || !l.Holder.HoldStarted {
		t.Fatalf("a run that stops before applying must not release the hold: %+v", l.Holder)
	}

	// The PR's next run takes the hold over again and applies successfully:
	// only then is the lock released, and the queued PR is promoted.
	if _, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 1, RunID: "r1-fix"}, ttl); err != nil || !ok {
		t.Fatalf("the PR's next run must take the hold over again, got ok=%v err=%v", ok, err)
	}
	l, err = s.ReleaseApplied(ctx, "api", "prod", 1, "r1-fix", ttl)
	if err != nil {
		t.Fatalf("ReleaseApplied: %v", err)
	}
	if l.Holder == nil || l.Holder.PR != 2 || l.Holder.HoldStarted {
		t.Fatalf("a successful apply must release the hold and promote the queue: %+v", l.Holder)
	}
}

// failingCASStore refuses every conditional write: a CAS outage mid-apply.
type failingCASStore struct {
	blob.Store
}

func (f *failingCASStore) PutIfMatch(ctx context.Context, key string, r io.Reader, ifMatch string) (*blob.Metadata, error) {
	return nil, errors.New("conditional write unavailable: simulated CAS outage")
}

// TestTryAcquireQueuedPRRerunKeepsPlace pins the re-run of a queued PR: it
// is reported as queued, keeps its place, and adds no second entry.
func TestTryAcquireQueuedPRRerunKeepsPlace(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 4, 20, 0, 0, 0, 0, time.UTC)
	s := newStore(t, now)

	for _, h := range []corelocks.Holder{{PR: 1, RunID: "r1"}, {PR: 2, RunID: "r2"}, {PR: 3, RunID: "r3"}} {
		if _, _, err := s.TryAcquire(ctx, "api", "prod", h, time.Hour); err != nil {
			t.Fatalf("seed PR %d: %v", h.PR, err)
		}
	}

	l, ok, err := s.TryAcquire(ctx, "api", "prod", corelocks.Holder{PR: 2, RunID: "r2-rerun"}, time.Hour)
	if err != nil {
		t.Fatalf("re-run of a queued PR must not error: %v", err)
	}
	if ok {
		t.Fatal("re-run of a queued PR must not acquire")
	}
	if l.Holder == nil || l.Holder.PR != 1 {
		t.Fatalf("holder changed: %+v", l.Holder)
	}
	if len(l.Queue) != 2 || l.Queue[0].PR != 2 || l.Queue[1].PR != 3 {
		t.Fatalf("queue = %+v, want PR 2 then PR 3", l.Queue)
	}
}
