// Package locks is the blob-backed lock storage layer. Composes the pure
// lock state machine (internal/core/locks) with any blob.Store.
// Conditional writes via If-Match; on precondition failure the retry loop
// re-reads and reapplies.
package locks

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/reeveops/reeve/internal/blob"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
)

// Store wraps a blob.Store with lock-specific key conventions.
type Store struct {
	store blob.Store
	// MaxRetries bounds the optimistic-concurrency retry loop.
	MaxRetries int
	// Now is injectable for tests.
	Now func() time.Time

	// cas verifies once that the backend enforces conditional writes.
	cas blob.CASProbe
}

// New returns a Store. MaxRetries defaults to 5.
func New(s blob.Store) *Store {
	return &Store{store: s, MaxRetries: 5, Now: time.Now}
}

// ErrConditionalWritesUnsupported is re-exported from internal/blob, where
// the probe now lives so the audit writer can share it.
var ErrConditionalWritesUnsupported = blob.ErrConditionalWritesUnsupported

// ensureCAS refuses to operate on a backend that does not enforce
// conditional writes: every lock guarantee rests on them.
func (s *Store) ensureCAS(ctx context.Context) error {
	return s.cas.Ensure(ctx, s.store)
}

// key builds the lock object key. Both components are slugged: project and
// stack names originate in the repo under review (Pulumi.yaml, stack
// filenames), and plan artifacts already sanitise for the same reason.
// The mapping is injective; keys are derived from real names only (see
// snapshotFor), never from names parsed back out of a key.
func (s *Store) key(project, stack string) string {
	return fmt.Sprintf("locks/%s/%s.json",
		blob.SlugComponent(project, "project"),
		blob.SlugComponent(stack, "stack"))
}

// Get reads the current lock state for a stack. Returns a fresh free lock
// if none exists yet.
func (s *Store) Get(ctx context.Context, project, stack string) (corelocks.Lock, string, error) {
	key := s.key(project, stack)
	rc, md, err := s.store.Get(ctx, key)
	if err != nil {
		if errors.Is(err, blob.ErrNotFound) {
			return corelocks.NewLock(project, stack, s.Now()), "", nil
		}
		return corelocks.Lock{}, "", err
	}
	defer rc.Close()
	var l corelocks.Lock
	if err := json.NewDecoder(rc).Decode(&l); err != nil {
		return corelocks.Lock{}, "", fmt.Errorf("decode lock: %w", err)
	}
	return l, md.ETag, nil
}

type lockSnapshot struct {
	lock corelocks.Lock
	etag string
}

// getByKey reads state and version at the listed key without reversing its slug.
func (s *Store) getByKey(ctx context.Context, key string) (lockSnapshot, error) {
	rc, md, err := s.store.Get(ctx, key)
	if err != nil {
		return lockSnapshot{}, err
	}
	defer rc.Close()
	var l corelocks.Lock
	if err := json.NewDecoder(rc).Decode(&l); err != nil {
		return lockSnapshot{}, fmt.Errorf("decode lock %s: %w", key, err)
	}
	return lockSnapshot{lock: l, etag: md.ETag}, nil
}

// snapshotFor validates the stored identity and retains the read for the walker.
func (s *Store) snapshotFor(ctx context.Context, key string) (lockSnapshot, bool) {
	snapshot, err := s.getByKey(ctx, key)
	if err != nil {
		slog.Debug("skipping unreadable lock object", "key", key, "err", err)
		return lockSnapshot{}, false
	}
	l := snapshot.lock
	if l.Project == "" || l.Stack == "" || s.key(l.Project, l.Stack) != key {
		slog.Debug("skipping lock whose content does not match its key", "key", key)
		return lockSnapshot{}, false
	}
	return snapshot, true
}

// TryAcquire runs the acquire transition with optimistic concurrency.
// acquired=true means the caller holds the lock after the call.
// acquired=false means the caller is queued. A PR already in the queue
// keeps its place. With corelocks.ErrHeldBySamePR, a different run of the
// same PR holds the lock and the caller must back off. The updated lock is
// always returned.
func (s *Store) TryAcquire(ctx context.Context, project, stack string, applicant corelocks.Holder, ttl time.Duration) (corelocks.Lock, bool, error) {
	return s.mutate(ctx, project, stack, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next, ok, err := corelocks.TryAcquire(cur, applicant, ttl, s.Now())
		if errors.Is(err, corelocks.ErrAlreadyHolder) {
			return next, true, nil // idempotent success
		}
		if errors.Is(err, corelocks.ErrAlreadyQueued) {
			// A re-run of a queued PR keeps its place and reports the
			// same lock wait as the first run.
			return next, false, nil
		}
		return next, ok, err
	})
}

// Release releases the lock. If pr+runID is the holder, the next queued
// applicant is promoted with a lease of ttl (<=0 falls back to the 4h
// default). A non-holder release only removes pr from the queue.
func (s *Store) Release(ctx context.Context, project, stack string, pr int, runID string, ttl time.Duration) (corelocks.Lock, error) {
	l, _, err := s.mutate(ctx, project, stack, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next, err := corelocks.Release(cur, pr, runID, ttl, s.Now())
		return next, false, err
	})
	return l, err
}

// ReleaseApplied frees the lock after the holder's apply succeeded,
// including a started hold. See corelocks.ReleaseApplied.
func (s *Store) ReleaseApplied(ctx context.Context, project, stack string, pr int, runID string, ttl time.Duration) (corelocks.Lock, error) {
	l, _, err := s.mutate(ctx, project, stack, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next, err := corelocks.ReleaseApplied(cur, pr, runID, ttl, s.Now())
		return next, false, err
	})
	return l, err
}

// RefreshLease runs the refresh-only transition with optimistic
// concurrency. It cannot install a holder or enqueue: when the caller no
// longer holds the lock the call fails with a *corelocks.LeaseLostError
// and nothing is written.
func (s *Store) RefreshLease(ctx context.Context, project, stack string, holder corelocks.Holder, ttl time.Duration) error {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return err
	}
	_, _, err = s.maintain(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next, ferr := corelocks.RefreshLease(cur, holder.PR, holder.RunID, ttl, s.Now())
		if ferr != nil {
			return cur, false, ferr
		}
		return next, true, nil
	})
	return err
}

// MarkHeld records that the run's APPLY phase began for holder: the lease
// no longer bounds the hold (HoldStarted), so expiry and heartbeat failure
// never free the lock or let another PR acquire. The hold ends only when
// the apply releases it or an explicit unlock clears it.
func (s *Store) MarkHeld(ctx context.Context, project, stack string, holder corelocks.Holder) error {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return err
	}
	_, _, err = s.maintain(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		if cur.Holder == nil || cur.Holder.PR != holder.PR || cur.Holder.RunID != holder.RunID {
			return cur, false, fmt.Errorf("cannot mark hold for %s/%s: lock is not held by PR #%d run %q", project, stack, holder.PR, holder.RunID)
		}
		if cur.Holder.HoldStarted {
			return cur, false, nil // already marked
		}
		next := *cur.Holder
		next.HoldStarted = true
		cur.Holder = &next
		cur.UpdatedAt = s.Now().UTC().Format(time.RFC3339)
		return cur, true, nil
	})
	return err
}

// RecordOutcome leaves the lock held by a run that ENDED without a clean
// release - failed, partial, or interrupted - and records why: the holder
// is unchanged (still PR #N with HoldStarted), plus the human-readable
// outcome, the run URL, the audit record key, and the time. The hold ends
// only with an explicit unlock.
func (s *Store) RecordOutcome(ctx context.Context, project, stack string, holder corelocks.Holder, outcome, runURL, auditKey string) error {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return fmt.Errorf("record %s for %s/%s: %w", outcome, project, stack, err)
	}
	_, _, err = s.maintain(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		if cur.Holder == nil || cur.Holder.PR != holder.PR || cur.Holder.RunID != holder.RunID {
			return cur, false, fmt.Errorf("cannot record %s for %s/%s: lock is no longer held by PR #%d run %q (already released or explicitly unlocked)", outcome, project, stack, holder.PR, holder.RunID)
		}
		if cur.Holder.Outcome == outcome && cur.Holder.AuditKey == auditKey {
			return cur, false, nil // already recorded
		}
		next := *cur.Holder
		next.Outcome = outcome
		next.RunURL = runURL
		next.AuditKey = auditKey
		next.RecordedAt = s.Now().UTC().Format(time.RFC3339)
		// The run has ended: end its lease so the PR's next run can take
		// the hold over. The hold itself stays.
		next.ExpiresAt = next.RecordedAt
		cur.Holder = &next
		cur.UpdatedAt = s.Now().UTC().Format(time.RFC3339)
		return cur, true, nil
	})
	return err
}

// StartHeartbeat spawns a goroutine that refreshes holder's lease every
// ttl/3 for as long as the work (an engine apply) runs, so an apply longer
// than locking.ttl is never evicted by the reaper mid-flight.
//
// The refresh is refresh-ONLY (RefreshLease): a heartbeat can never install
// a holder or enqueue. When the lease is lost - released, reaped, or
// force-unlocked mid-operation - the heartbeat reports it once through
// onLost (reason text describing the observed lock state) and stops
// refreshing. The caller owns the abort: cancel the engine and fail the
// operation. A refresh failure that is NOT an ownership loss (the CAS store
// looks unhealthy) logs a warning and keeps trying - a transient storage
// error does not kill a running apply, but an ownerless lease may not hide
// inside one.
//
// The heartbeat stops when ctx is cancelled or the returned stop func is
// called (stop blocks until the goroutine has exited; it is safe to call
// more than once).
func (s *Store) StartHeartbeat(ctx context.Context, project, stack string, holder corelocks.Holder, ttl time.Duration, onLost func(reason string)) (stop func()) {
	if s == nil || ttl <= 0 {
		return func() {}
	}
	interval := ttl / 3
	if interval <= 0 {
		interval = time.Second
	}
	done := make(chan struct{})
	exited := make(chan struct{})
	var once sync.Once
	lostOnce := sync.Once{}
	var lastOK atomic.Pointer[time.Time]
	go func() {
		defer close(exited)
		t := time.NewTicker(interval)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				err := s.RefreshLease(ctx, project, stack, holder, ttl)
				switch {
				case err == nil:
					now := time.Now().UTC()
					lastOK.Store(&now)
					// lease extended
				case ctx.Err() != nil:
					// The work ended while the refresh was in flight;
					// nothing left to report.
					return
				default:
					var lost *corelocks.LeaseLostError
					if errors.As(err, &lost) {
						// Ownership loss is terminal. Report it once and
						// stop refreshing - the caller must abort; a
						// heartbeat cannot (and must not) re-acquire.
						lostOnce.Do(func() {
							slog.Warn("lock lost mid-operation; abort requested",
								"project", project, "stack", stack, "pr", holder.PR,
								"run_id", holder.RunID, "state", lost.Error())
							if onLost != nil {
								onLost(lossReason(lost))
							}
						})
						return
					}
					if last := lastOK.Load(); last != nil {
						slog.Warn("lock heartbeat refresh failed - CAS store may be unhealthy; the hold persists regardless",
							"project", project, "stack", stack, "pr", holder.PR,
							"run_id", holder.RunID, "last_successful_refresh", last.UTC().Format(time.RFC3339), "err", err)
					} else {
						slog.Warn("lock heartbeat refresh failed - CAS store may be unhealthy; the hold persists regardless (no successful refresh yet)",
							"project", project, "stack", stack, "pr", holder.PR,
							"run_id", holder.RunID, "err", err)
					}
				}
			}
		}
	}()
	return func() {
		once.Do(func() { close(done) })
		<-exited
	}
}

// lossReason phrases the observed lock state for the caller's abort message:
// what remains after the lease was lost.
func lossReason(lost *corelocks.LeaseLostError) string {
	switch {
	case lost.Released:
		return "released; the lock has no holder"
	case lost.HeldByPR != 0 && lost.HeldByOtherRun:
		return fmt.Sprintf("now held by another run of PR #%d", lost.HeldByPR)
	case lost.HeldByPR != 0:
		return fmt.Sprintf("now held by PR #%d", lost.HeldByPR)
	default:
		return "state unknown at loss detection"
	}
}

// ErrHolderActive is returned (force=false) when the PR holds the lock
// with an unexpired lease - most likely an apply still running. Callers
// surface a "re-run with --force" hint instead of clearing the holder.
var ErrHolderActive = errors.New("pr holds this lock with an active lease")

// holderActive reports whether pr (optionally scoped to runID) is the
// current holder with an unexpired lease.
func holderActive(l corelocks.Lock, pr int, runID string, now time.Time) bool {
	if l.Holder == nil || l.Holder.PR != pr {
		return false
	}
	if runID != "" && l.Holder.RunID != runID {
		return false
	}
	// A started hold is released only on purpose (--force), whatever its
	// lease says: the run that failed ended its lease when it recorded why.
	if l.Holder.HoldStarted {
		return true
	}
	exp, err := time.Parse(time.RFC3339, l.Holder.ExpiresAt)
	return err == nil && now.Before(exp)
}

// UnlockPR removes pr from holder or queue across a stack. Silent if absent.
// Intended for PR merge/close cleanup. runID "" matches any run of the pr;
// a non-empty runID skips a holder from a different live run of the same
// pr untouched. ttl bounds the promoted holder's lease. force=false refuses
// (ErrHolderActive) to clear a holder whose lease is still active.
func (s *Store) UnlockPR(ctx context.Context, project, stack string, pr int, runID string, ttl time.Duration, force bool) (corelocks.Lock, error) {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return corelocks.Lock{}, err
	}
	l, _, err = s.unlockSnapshot(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, pr, runID, ttl, force)
	return l, err
}

func (s *Store) unlockSnapshot(ctx context.Context, key string, snapshot lockSnapshot, pr int, runID string, ttl time.Duration, force bool) (corelocks.Lock, bool, error) {
	return s.maintain(ctx, key, snapshot, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		if !force && holderActive(cur, pr, runID, s.Now()) {
			return cur, false, ErrHolderActive
		}
		next := corelocks.UnlockPR(cur, pr, runID, ttl, s.Now())
		sameHolder := cur.Holder == nil && next.Holder == nil ||
			cur.Holder != nil && next.Holder != nil && *cur.Holder == *next.Holder
		return next, !sameHolder || !slices.Equal(cur.Queue, next.Queue), nil
	})
}

// UnlockRun removes only the reservation owned by pr+runID. It deliberately
// has no active-holder refusal: the caller is the denied run cleaning up its
// own reservation, which may have been promoted while its gates were running.
// A different run of the same PR is left untouched, in both holder and queue.
func (s *Store) UnlockRun(ctx context.Context, project, stack string, pr int, runID string, ttl time.Duration) (corelocks.Lock, error) {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return corelocks.Lock{}, err
	}
	l, _, err = s.maintain(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next := corelocks.UnlockRun(cur, pr, runID, ttl, s.Now())
		sameHolder := cur.Holder == nil && next.Holder == nil ||
			cur.Holder != nil && next.Holder != nil && *cur.Holder == *next.Holder
		return next, !sameHolder || !slices.Equal(cur.Queue, next.Queue), nil
	})
	return l, err
}

// UnlockPRAll removes pr from holder/queue across every stored lock.
// Returns the number of locks the pr was removed from plus the
// "project/stack" refs that were SKIPPED because the pr holds them with
// an active lease (force=false only; queue entries are always removed).
// Called by a finishing apply run (runID-scoped, force=true) so the PR
// does not linger in queues for stacks it no longer needs, and by
// `reeve locks unlock --pr N` / the "/reeve unlock" PR comment (runID "")
// for closed or abandoned PRs.
func (s *Store) UnlockPRAll(ctx context.Context, pr int, runID string, ttl time.Duration, force bool) (int, []string, error) {
	keys, err := s.store.List(ctx, "locks")
	if err != nil {
		return 0, nil, err
	}
	var n int
	var active []string
	for _, k := range keys {
		if !strings.HasSuffix(k, ".json") {
			continue
		}
		snapshot, ok := s.snapshotFor(ctx, k)
		if !ok {
			continue
		}
		cur := snapshot.lock
		if !involvesPR(cur, pr) {
			continue // avoid rewriting lock blobs the PR never touched
		}
		_, changed, err := s.unlockSnapshot(ctx, k, snapshot, pr, runID, ttl, force)
		if err != nil {
			if errors.Is(err, ErrHolderActive) {
				active = append(active, cur.Project+"/"+cur.Stack)
				continue
			}
			return n, active, err
		}
		if changed {
			n++
		}
	}
	return n, active, nil
}

func involvesPR(l corelocks.Lock, pr int) bool {
	if l.Holder != nil && l.Holder.PR == pr {
		return true
	}
	for _, q := range l.Queue {
		if q.PR == pr {
			return true
		}
	}
	return false
}

// ForceUnlock is the admin-override release. It clears the holder
// regardless of PR, promotes the queue with a lease of ttl (<=0 falls
// back to the 4h default). Callers verify admin auth before invoking
// (via shared.yaml locking.admin_override.allowed).
func (s *Store) ForceUnlock(ctx context.Context, project, stack string, ttl time.Duration) (corelocks.Lock, error) {
	l, _, err := s.mutate(ctx, project, stack, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		cur.Holder = nil
		cur = forcePromoteQueue(cur, s.Now(), ttl)
		cur.UpdatedAt = s.Now().UTC().Format(time.RFC3339)
		return cur, false, nil
	})
	return l, err
}

func forcePromoteQueue(l corelocks.Lock, now time.Time, ttl time.Duration) corelocks.Lock {
	if ttl <= 0 {
		ttl = 4 * time.Hour
	}
	if l.Holder != nil || len(l.Queue) == 0 {
		return l
	}
	next := l.Queue[0]
	l.Queue = l.Queue[1:]
	l.Holder = &corelocks.Holder{
		PR:         next.PR,
		CommitSHA:  next.CommitSHA,
		RunID:      next.RunID,
		Actor:      next.Actor,
		AcquiredAt: now.UTC().Format(time.RFC3339),
		ExpiresAt:  now.Add(ttl).UTC().Format(time.RFC3339),
		// Same provenance rule as corelocks.promoteNext: the queued run has
		// already exited, so the reservation is adoptable by its PR.
		Promoted: true,
	}
	return l
}

// Reap evicts an expired holder. Returns (lock, evicted). ttl bounds the
// promoted holder's lease; <=0 falls back to the 4h default.
func (s *Store) Reap(ctx context.Context, project, stack string, ttl time.Duration) (corelocks.Lock, bool, error) {
	l, etag, err := s.Get(ctx, project, stack)
	if err != nil {
		return corelocks.Lock{}, false, err
	}
	return s.reapSnapshot(ctx, s.key(project, stack), lockSnapshot{lock: l, etag: etag}, ttl)
}

func (s *Store) reapSnapshot(ctx context.Context, key string, snapshot lockSnapshot, ttl time.Duration) (corelocks.Lock, bool, error) {
	return s.maintain(ctx, key, snapshot, func(cur corelocks.Lock) (corelocks.Lock, bool, error) {
		next, ev := corelocks.Reap(cur, ttl, s.Now())
		return next, ev, nil
	})
}

// ReapAll walks locks/ and reaps expired holders across every stack.
// ttl bounds promoted holders' leases; <=0 falls back to the 4h default.
func (s *Store) ReapAll(ctx context.Context, ttl time.Duration) (int, error) {
	keys, err := s.store.List(ctx, "locks")
	if err != nil {
		return 0, err
	}
	var n int
	for _, k := range keys {
		if !strings.HasSuffix(k, ".json") {
			continue
		}
		snapshot, ok := s.snapshotFor(ctx, k)
		if !ok {
			continue
		}
		_, evicted, err := s.reapSnapshot(ctx, k, snapshot, ttl)
		if err != nil {
			return n, err
		}
		if evicted {
			n++
		}
	}
	return n, nil
}

// ListAll returns every lock currently stored.
func (s *Store) ListAll(ctx context.Context) ([]corelocks.Lock, error) {
	keys, err := s.store.List(ctx, "locks")
	if err != nil {
		return nil, err
	}
	var out []corelocks.Lock
	for _, k := range keys {
		if !strings.HasSuffix(k, ".json") {
			continue
		}
		snapshot, ok := s.snapshotFor(ctx, k)
		if !ok {
			continue
		}
		out = append(out, snapshot.lock)
	}
	return out, nil
}

// maintain reuses a validated read and writes only a changed maintenance transition.
// Acquire and heartbeat use mutate because renewing a lease must still write.
func (s *Store) maintain(ctx context.Context, key string, snapshot lockSnapshot,
	fn func(corelocks.Lock) (corelocks.Lock, bool, error),
) (corelocks.Lock, bool, error) {
	for attempt := 0; attempt <= s.MaxRetries; attempt++ {
		cur := snapshot.lock
		if cur.Project == "" || cur.Stack == "" || s.key(cur.Project, cur.Stack) != key {
			return corelocks.Lock{}, false, fmt.Errorf("lock content does not match key %s", key)
		}
		next, changed, err := fn(cur)
		if err != nil || !changed {
			return cur, false, err
		}
		if err := s.ensureCAS(ctx); err != nil {
			return corelocks.Lock{}, false, err
		}
		data, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return corelocks.Lock{}, false, err
		}
		_, err = s.store.PutIfMatch(ctx, key, bytes.NewReader(data), snapshot.etag)
		if err == nil {
			return next, true, nil
		}
		if !errors.Is(err, blob.ErrPreconditionFailed) {
			return corelocks.Lock{}, false, err
		}
		if attempt == s.MaxRetries {
			break
		}
		snapshot, err = s.getByKey(ctx, key)
		if errors.Is(err, blob.ErrNotFound) {
			return corelocks.NewLock(cur.Project, cur.Stack, s.Now()), false, nil
		}
		if err != nil {
			return corelocks.Lock{}, false, err
		}
	}
	return corelocks.Lock{}, false, fmt.Errorf("lock %s: exceeded %d retries", key, s.MaxRetries)
}

// mutate is the conditional-write retry loop.
func (s *Store) mutate(
	ctx context.Context, project, stack string,
	fn func(corelocks.Lock) (corelocks.Lock, bool, error),
) (corelocks.Lock, bool, error) {
	// Every lock mutation rides PutIfMatch; refuse to mutate at all on a
	// backend that does not enforce the precondition (probe runs once).
	if err := s.ensureCAS(ctx); err != nil {
		return corelocks.Lock{}, false, err
	}
	key := s.key(project, stack)
	for attempt := 0; attempt <= s.MaxRetries; attempt++ {
		cur, etag, err := s.Get(ctx, project, stack)
		if err != nil {
			return corelocks.Lock{}, false, err
		}
		next, flag, fnErr := fn(cur)
		data, err := json.MarshalIndent(next, "", "  ")
		if err != nil {
			return corelocks.Lock{}, false, err
		}
		_, putErr := s.store.PutIfMatch(ctx, key, bytes.NewReader(data), etag)
		if putErr == nil {
			return next, flag, fnErr
		}
		if !errors.Is(putErr, blob.ErrPreconditionFailed) {
			return corelocks.Lock{}, false, putErr
		}
		// Lost the race - retry.
	}
	return corelocks.Lock{}, false, fmt.Errorf("lock %s/%s: exceeded %d retries", project, stack, s.MaxRetries)
}
