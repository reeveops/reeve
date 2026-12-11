package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/reeveops/reeve/internal/audit"
	"github.com/reeveops/reeve/internal/blob"
	"github.com/reeveops/reeve/internal/blob/filesystem"
	blocks "github.com/reeveops/reeve/internal/blob/locks"
	corelocks "github.com/reeveops/reeve/internal/core/locks"
)

// lockRepo scaffolds a repo (via init) whose bucket is the local
// filesystem, and returns the lock store bound to it.
func lockRepo(t *testing.T) (string, *blocks.Store) {
	t.Helper()
	fakeTTY(t, false)
	root := pulumiRepo(t)
	if out, err := runReeve(t, "init"); err != nil {
		t.Fatalf("init: %v\n%s", err, out)
	}
	fs, err := filesystem.New(filepath.Join(root, ".reeve-state"))
	if err != nil {
		t.Fatal(err)
	}
	return root, blocks.New(fs)
}

func acquire(t *testing.T, s *blocks.Store, project, stack string, pr int) {
	t.Helper()
	_, ok, err := s.TryAcquire(context.Background(), project, stack,
		corelocks.Holder{PR: pr, Actor: "alice", RunID: "r1", CommitSHA: "0000000"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatalf("PR #%d did not acquire %s/%s", pr, project, stack)
	}
}

func enqueue(t *testing.T, s *blocks.Store, project, stack string, pr int) {
	t.Helper()
	_, ok, err := s.TryAcquire(context.Background(), project, stack,
		corelocks.Holder{PR: pr, Actor: "bob", RunID: "r2", CommitSHA: "1111111"}, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatalf("PR #%d unexpectedly acquired %s/%s", pr, project, stack)
	}
}

func TestLocksListEmpty(t *testing.T) {
	lockRepo(t)
	out, err := runReeve(t, "locks", "list")
	if err != nil {
		t.Fatalf("locks list: %v\n%s", err, out)
	}
	if !strings.Contains(out, "no locks") {
		t.Errorf("expected 'no locks':\n%s", out)
	}
}

func TestLocksListShowsHolderAndQueue(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	enqueue(t, s, "proj", "dev", 8)

	out, err := runReeve(t, "locks", "list")
	if err != nil {
		t.Fatalf("locks list: %v\n%s", err, out)
	}
	for _, want := range []string{"proj/dev", "held", "PR #7", "queue=1"} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestLocksExplain(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	enqueue(t, s, "proj", "dev", 8)

	out, err := runReeve(t, "locks", "explain", "proj/dev")
	if err != nil {
		t.Fatalf("locks explain: %v\n%s", err, out)
	}
	for _, want := range []string{
		"lock: proj/dev",
		"status: held",
		"holder: PR #7",
		"actor=alice",
		"queue:",
		"1. PR #8",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestLocksExplainFreeLock(t *testing.T) {
	lockRepo(t)
	out, err := runReeve(t, "locks", "explain", "proj/dev")
	if err != nil {
		t.Fatalf("locks explain: %v\n%s", err, out)
	}
	if !strings.Contains(out, "holder: (free)") {
		t.Errorf("expected free holder:\n%s", out)
	}
}

func TestLocksExplainBadRef(t *testing.T) {
	lockRepo(t)
	_, err := runReeve(t, "locks", "explain", "not-a-ref")
	if err == nil || !strings.Contains(err.Error(), "expected project/stack") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocksReapExpired(t *testing.T) {
	root, _ := lockRepo(t)

	// Seed an expired holder directly: the state machine will never
	// produce one on demand.
	past := time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	lock := corelocks.Lock{
		Project: "proj", Stack: "dev",
		Holder: &corelocks.Holder{
			PR: 7, Actor: "alice", RunID: "r1",
			AcquiredAt: past, ExpiresAt: past,
		},
		Queue:     []corelocks.QueueItem{},
		UpdatedAt: past,
	}
	raw, _ := json.Marshal(lock)
	path := filepath.Join(root, ".reeve-state", "locks", "proj")
	if err := os.MkdirAll(path, 0o750); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(path, "dev.json"), string(raw))

	out, err := runReeve(t, "locks", "reap")
	if err != nil {
		t.Fatalf("locks reap: %v\n%s", err, out)
	}
	if !strings.Contains(out, "reaped 1 expired lock(s)") {
		t.Errorf("expected one reaped lock:\n%s", out)
	}
}

func TestLocksReapNothingToDo(t *testing.T) {
	lockRepo(t)
	out, err := runReeve(t, "locks", "reap")
	if err != nil {
		t.Fatalf("locks reap: %v\n%s", err, out)
	}
	if !strings.Contains(out, "reaped 0 expired lock(s)") {
		t.Errorf("expected zero reaped:\n%s", out)
	}
}

func TestLocksUnlockRequiresStackOrPR(t *testing.T) {
	lockRepo(t)
	_, err := runReeve(t, "locks", "unlock", "--actor", "admin")
	if err == nil || !strings.Contains(err.Error(), "<project/stack> is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocksUnlockBadRef(t *testing.T) {
	lockRepo(t)
	_, err := runReeve(t, "locks", "unlock", "not-a-ref", "--actor", "admin")
	if err == nil || !strings.Contains(err.Error(), "expected project/stack") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocksUnlockForceClearsHolderAndPromotesQueue(t *testing.T) {
	root, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	enqueue(t, s, "proj", "dev", 8)
	// The admin allowlist must name who may force-unlock; an empty list is
	// a denial (D1), so this test's override lists the actor.
	setAdminOverride(t, root, "  admin_override:\n    allowed: [admin]\n")

	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--actor", "admin", "--reason", "stuck apply")
	if err != nil {
		t.Fatalf("locks unlock: %v\n%s", err, out)
	}
	if !strings.Contains(out, "unlocked proj/dev by actor=admin") {
		t.Errorf("missing unlock line:\n%s", out)
	}
	if !strings.Contains(out, "promoted PR #8 from queue") {
		t.Errorf("queue head not promoted:\n%s", out)
	}

	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 8 {
		t.Errorf("holder after unlock = %+v, want PR #8", l.Holder)
	}
}

// TestLocksUnlockEmptyAllowlistDenies pins D1: an empty (or unset)
// locking.admin_override.allowed denies EVERYONE. The old behavior treated
// "unset" as "anyone", which made the gate decorative by default. The
// refusal names the lock, the rule, and the fix, and nothing mutated.
func TestLocksUnlockEmptyAllowlistDenies(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)

	_, err := runReeve(t, "locks", "unlock", "proj/dev",
		"--actor", "alice", "--reason", "stuck apply")
	want := "force-unlock refused: locking.admin_override.allowed is empty, so no one may force-unlock proj/dev; add the actor's GitHub login to locking.admin_override.allowed in shared.yaml"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("empty allowlist must deny with the exact refusal:\nwant: %s\ngot:  %v", want, err)
	}

	// The refusal happened before any mutation: the holder is untouched.
	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 7 {
		t.Fatalf("lock state must be unchanged after the refusal: %+v", l.Holder)
	}
}

// setAdminOverride injects an admin_override block into the scaffolded
// shared.yaml's existing locking section.
func setAdminOverride(t *testing.T, root, block string) {
	t.Helper()
	path := filepath.Join(root, ".reeve", "shared.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const anchor = "locking:\n"
	if !strings.Contains(string(data), anchor) {
		t.Fatal("scaffolded shared.yaml has no locking block")
	}
	updated := strings.Replace(string(data), anchor, anchor+block, 1)
	mustWrite(t, path, updated)
}

func TestLocksUnlockAdminGateRequiresReason(t *testing.T) {
	root, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	setAdminOverride(t, root, "  admin_override:\n    requires_reason: true\n")

	_, err := runReeve(t, "locks", "unlock", "proj/dev", "--actor", "admin")
	if err == nil || !strings.Contains(err.Error(), "--reason is required") {
		t.Fatalf("err = %v", err)
	}
}

func TestLocksUnlockAdminGateActorAllowlist(t *testing.T) {
	root, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	setAdminOverride(t, root, "  admin_override:\n    allowed: [\"@alice\"]\n")

	_, err := runReeve(t, "locks", "unlock", "proj/dev", "--actor", "mallory")
	if err == nil || !strings.Contains(err.Error(), `force-unlock refused proj/dev: actor "mallory" is not in locking.admin_override.allowed; add the actor to that list (shared.yaml locking.admin_override.allowed) and re-run`) {
		t.Fatalf("err = %v", err)
	}

	// The @-prefix on either side must not matter.
	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--actor", "alice")
	if err != nil {
		t.Fatalf("allowed actor rejected: %v\n%s", err, out)
	}
}

func TestLocksUnlockPRRemovesQueuedEntry(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	enqueue(t, s, "proj", "dev", 8)

	// PR-scoped removal is not admin-gated and only touches PR #8's
	// entries; PR #7 keeps holding.
	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--pr", "8", "--actor", "bob")
	if err != nil {
		t.Fatalf("locks unlock --pr: %v\n%s", err, out)
	}
	if !strings.Contains(out, "removed PR #8 from proj/dev") {
		t.Errorf("missing removal line:\n%s", out)
	}
	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder == nil || l.Holder.PR != 7 {
		t.Errorf("holder = %+v, want PR #7 untouched", l.Holder)
	}
	if len(l.Queue) != 0 {
		t.Errorf("queue = %+v, want empty", l.Queue)
	}
}

func TestLocksUnlockPRActiveHolderNeedsForce(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)

	_, err := runReeve(t, "locks", "unlock", "proj/dev", "--pr", "7", "--actor", "alice")
	if err == nil || !strings.Contains(err.Error(), "--force") || !strings.Contains(err.Error(), "most likely still running") {
		t.Fatalf("active holder should be refused without --force, worded by the real state: %v", err)
	}

	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--pr", "7", "--actor", "alice", "--force")
	if err != nil {
		t.Fatalf("--force: %v\n%s", err, out)
	}
	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder != nil {
		t.Errorf("holder = %+v, want cleared", l.Holder)
	}
}

func TestLocksUnlockPRAllStacks(t *testing.T) {
	_, s := lockRepo(t)
	acquire(t, s, "proj", "dev", 7)
	enqueue(t, s, "proj", "dev", 9)
	acquire(t, s, "proj", "prod", 9)

	// Without a stack arg, --pr sweeps every lock the PR is involved in.
	// PR #9 holds proj/prod with an active lease, so the sweep reports it
	// and asks for --force.
	_, err := runReeve(t, "locks", "unlock", "--pr", "9", "--actor", "bob")
	if err == nil || !strings.Contains(err.Error(), "proj/prod") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v", err)
	}

	out, err := runReeve(t, "locks", "unlock", "--pr", "9", "--actor", "bob", "--force")
	if err != nil {
		t.Fatalf("--force sweep: %v\n%s", err, out)
	}
	if !strings.Contains(out, "removed PR #9 from") {
		t.Errorf("missing sweep line:\n%s", out)
	}
	l, _, err := s.Get(context.Background(), "proj", "prod")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder != nil {
		t.Errorf("proj/prod holder = %+v, want cleared", l.Holder)
	}
}

func TestActorAllowed(t *testing.T) {
	cases := []struct {
		name    string
		actor   string
		allowed []string
		want    bool
	}{
		{"plain match", "alice", []string{"alice"}, true},
		{"actor with at", "@alice", []string{"alice"}, true},
		{"allowed with at", "alice", []string{"@alice"}, true},
		{"both with at", "@alice", []string{"@alice"}, true},
		{"no match", "mallory", []string{"@alice", "@bob"}, false},
		{"empty allowed", "alice", nil, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := actorAllowed(tc.actor, tc.allowed); got != tc.want {
				t.Errorf("actorAllowed(%q, %v) = %v, want %v", tc.actor, tc.allowed, got, tc.want)
			}
		})
	}
}

func TestSplitRef(t *testing.T) {
	if got := splitRef("proj/dev"); got == nil || got[0] != "proj" || got[1] != "dev" {
		t.Errorf("splitRef(proj/dev) = %v", got)
	}
	if got := splitRef("proj/dev/extra"); got == nil || got[0] != "proj" || got[1] != "dev/extra" {
		t.Errorf("splitRef splits on the first slash only: %v", got)
	}
	if got := splitRef("nope"); got != nil {
		t.Errorf("splitRef(nope) = %v, want nil", got)
	}
}

// TestForceUnlockWritesFailedCompletionOnUnlockError pins the audit
// close-out: when the force path's mutation attempt errors AFTER the intent
// record exists, a "failed" completion record is written - the audit trail
// must never end on an open intent. The reachable error here is a lock
// object whose content does not match its key, which the earlier pre-read
// (a raw decode, no key validation) accepts but UnlockPR refuses.
func TestForceUnlockWritesFailedCompletionOnUnlockError(t *testing.T) {
	root, s := lockRepo(t)
	setAdminOverride(t, root, "  admin_override:\n    allowed: [mallory]\n")
	acquire(t, s, "proj", "dev", 7)

	// Corrupt the lock object: content that does not match its key.
	lockPath := filepath.Join(root, ".reeve-state", "locks", "proj", "dev.json")
	bad := `{"project":"other","stack":"x","holder":null,"queue":[],"updated_at":"2026-01-01T00:00:00Z"}`
	if err := os.WriteFile(lockPath, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := runReeve(t, "locks", "unlock", "proj/dev", "--pr", "7", "--force",
		"--actor", "mallory", "--reason", "audit close-out")
	if err == nil || !strings.Contains(err.Error(), "lock content does not match key") {
		t.Fatalf("expected the mismatched-content refusal, got %v", err)
	}

	// The intent record must be closed out with a failed completion.
	fs, err := filesystem.New(filepath.Join(root, ".reeve-state"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := fs.List(context.Background(), "audit/")
	if err != nil {
		t.Fatal(err)
	}
	var intents, failures int
	for _, k := range keys {
		data, _, err := filesystem.ReadBytes(context.Background(), fs, k)
		if err != nil {
			t.Fatal(err)
		}
		var e audit.Entry
		if err := json.Unmarshal(data, &e); err != nil {
			t.Fatalf("decode audit entry %s: %v", k, err)
		}
		if e.Op != "force_unlock" || e.LockOverride == nil {
			continue
		}
		switch e.Outcome {
		case "force_unlock_intent":
			intents++
			if !strings.Contains(e.LockOverride.Reason, "audit close-out") {
				t.Fatalf("intent reason = %q", e.LockOverride.Reason)
			}
		case "failed":
			failures++
			if len(e.Stacks) != 1 || e.Stacks[0].Status != "force_unlock_failed" {
				t.Fatalf("failed completion stacks = %+v", e.Stacks)
			}
			if !strings.Contains(e.Stacks[0].Error, "lock content does not match key") {
				t.Fatalf("failed completion must carry the refusal: %+v", e.Stacks[0])
			}
		}
	}
	if intents != 1 || failures != 1 {
		t.Fatalf("audit entries: intents=%d failed-completions=%d, want 1 and 1", intents, failures)
	}
}

func TestShortEtag(t *testing.T) {
	if got := shortEtag("short"); got != "short" {
		t.Errorf("shortEtag(short) = %q", got)
	}
	long := strings.Repeat("a", 20)
	if got := shortEtag(long); got != strings.Repeat("a", 12)+"…" {
		t.Errorf("shortEtag(long) = %q", got)
	}
}

// TestForceUnlockWritesAuditRecord pins the audit gate on the dangerous
// unlock shape: an admin force-unlock and a --pr --force removal (what a
// `/reeve unlock --force` comment dispatches) must record actor, stack,
// previous holder, and any promotion, and the recorded reason must pass
// through redaction.
func TestForceUnlockWritesAuditRecord(t *testing.T) {
	secretReason := "ghp_" + strings.Repeat("A", 36) + " emergency unlock"
	for _, tc := range []struct {
		name   string
		args   []string
		scope  string
		wantPR int
	}{
		{"admin force-unlock", []string{"proj/dev", "--force", "--actor", "mallory", "--reason", secretReason}, "admin", 7},
		{"pr-scoped force removal", []string{"proj/dev", "--pr", "7", "--force", "--actor", "mallory", "--reason", secretReason}, "pr", 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, s := lockRepo(t)
			// The admin allowlist is set explicitly so this test holds both
			// before and after admin-override-empty-denies merges: an empty
			// list denies everyone once that lands.
			setAdminOverride(t, root, "  admin_override:\n    allowed: [mallory]\n")
			acquire(t, s, "proj", "dev", tc.wantPR)
			enqueue(t, s, "proj", "dev", 8)

			out, err := runReeve(t, append([]string{"locks", "unlock"}, tc.args...)...)
			if err != nil {
				t.Fatalf("locks unlock: %v\n%s", err, out)
			}

			// The override took effect: holder cleared, queue promoted.
			l, _, err := s.Get(context.Background(), "proj", "dev")
			if err != nil {
				t.Fatal(err)
			}
			if l.Holder == nil || l.Holder.PR != 8 {
				t.Fatalf("queue must be promoted after the override: %+v", l.Holder)
			}

			// The audit record exists: an intent entry written BEFORE the
			// mutation and a completion after it.
			fs, err := filesystem.New(filepath.Join(root, ".reeve-state"))
			if err != nil {
				t.Fatal(err)
			}
			keys, err := fs.List(context.Background(), "audit/")
			if err != nil {
				t.Fatal(err)
			}
			var intents, completions []audit.Entry
			for _, k := range keys {
				data, _, err := filesystem.ReadBytes(context.Background(), fs, k)
				if err != nil {
					t.Fatalf("read %s: %v", k, err)
				}
				var e audit.Entry
				if err := json.Unmarshal(data, &e); err != nil {
					t.Fatalf("decode audit entry %s: %v", k, err)
				}
				if e.Op != "force_unlock" || e.LockOverride == nil {
					t.Fatalf("audit entry %s is not a force-unlock record: %+v", k, e)
				}
				if e.LockOverride.Scope != tc.scope {
					t.Fatalf("scope = %q, want %q", e.LockOverride.Scope, tc.scope)
				}
				if e.Actor != "mallory" {
					t.Fatalf("actor = %q, want mallory", e.Actor)
				}
				prev := e.LockOverride.Previous
				if len(prev) != 1 || prev[0].Project != "proj" || prev[0].Stack != "dev" ||
					prev[0].PR != tc.wantPR || prev[0].Actor != "alice" || !prev[0].Active {
					t.Fatalf("previous holder = %+v, want PR #%d by alice, active", prev, tc.wantPR)
				}
				if strings.Contains(e.LockOverride.Reason, secretReason[:8]) {
					t.Fatalf("audit reason contains the raw secret: %q", e.LockOverride.Reason)
				}
				if !strings.Contains(e.LockOverride.Reason, "[redacted]") {
					t.Fatalf("audit reason must be redacted: %q", e.LockOverride.Reason)
				}
				switch e.Outcome {
				case "force_unlock_intent":
					intents = append(intents, e)
				case "success":
					if e.LockOverride.PromotedPR != 8 {
						t.Fatalf("promoted PR = %d, want 8", e.LockOverride.PromotedPR)
					}
					completions = append(completions, e)
				}
			}
			if len(intents) != 1 || len(completions) != 1 {
				t.Fatalf("audit entries: intents=%d completions=%d, want 1 each", len(intents), len(completions))
			}
			// The intent entry was written write-once before the mutation:
			// it and the completion carry distinct run ids.
			if intents[0].RunID != completions[0].RunID+"-intent" {
				t.Fatalf("intent run id %q must pair with completion %q", intents[0].RunID, completions[0].RunID)
			}
		})
	}
}

// TestFailingIntentAuditWriteRefusesForceUnlock pins the hard gate on the
// audit record: when the INTENT write cannot land, the force-unlock is
// refused - the command errors naming the audit failure, the holder and
// queue are unchanged, and no audit record (intent or completion) exists.
// Both the admin shape and the --pr --force shape are covered; a write-once
// failure at the filesystem level (a read-only audit directory) is the
// deterministic route to a failed intent write.
func TestFailingIntentAuditWriteRefusesForceUnlock(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"admin force-unlock", []string{"proj/dev", "--force", "--actor", "mallory", "--reason", "no audit, no override"}},
		{"pr-scoped force removal", []string{"proj/dev", "--pr", "7", "--force", "--actor", "mallory", "--reason", "no audit, no override"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, s := lockRepo(t)
			setAdminOverride(t, root, "  admin_override:\n    allowed: [mallory]\n")
			acquire(t, s, "proj", "dev", 7)
			enqueue(t, s, "proj", "dev", 8)

			// The audit write surface fails at the filesystem level: the
			// audit directory is read-only, so the intent write - and the
			// key's directory creation under it - always fails.
			auditDir := filepath.Join(root, ".reeve-state", "audit")
			if err := os.MkdirAll(auditDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(auditDir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(auditDir, 0o700) })

			_, err := runReeve(t, append([]string{"locks", "unlock"}, tc.args...)...)
			if err == nil || !strings.Contains(err.Error(), "audit record could not be written") {
				t.Fatalf("the refused intent must name the audit failure: %v", err)
			}

			// The holder and the queue are unchanged.
			l, _, gerr := s.Get(context.Background(), "proj", "dev")
			if gerr != nil {
				t.Fatal(gerr)
			}
			if l.Holder == nil || l.Holder.PR != 7 {
				t.Fatalf("the holder must be untouched by the refused unlock: %+v", l.Holder)
			}
			found8 := false
			for _, q := range l.Queue {
				if q.PR == 8 {
					found8 = true
				}
			}
			if !found8 {
				t.Fatalf("the queue must be untouched by the refused unlock: %+v", l.Queue)
			}

			// No audit record exists - no failed-intent entry, no completion.
			fs, ferr := filesystem.New(filepath.Join(root, ".reeve-state"))
			if ferr != nil {
				t.Fatal(ferr)
			}
			keys, lerr := fs.List(context.Background(), "audit/")
			if lerr != nil {
				t.Fatal(lerr)
			}
			if len(keys) != 0 {
				t.Fatalf("a refused unlock must leave no audit record: %v", keys)
			}
		})
	}
}

// preconditionAuditStore preserves the CAS probe but deterministically refuses
// the actual audit create with the write-once precondition error.
type preconditionAuditStore struct {
	blob.Store
}

func (s *preconditionAuditStore) PutIfMatch(ctx context.Context, key string, r io.Reader, ifMatch string) (*blob.Metadata, error) {
	if strings.HasPrefix(key, "audit/") {
		return nil, blob.ErrPreconditionFailed
	}
	return s.Store.PutIfMatch(ctx, key, r, ifMatch)
}

func TestUnlockIntentPreconditionFailureRefuses(t *testing.T) {
	root, _ := lockRepo(t)
	fs, err := filesystem.New(filepath.Join(root, ".reeve-state"))
	if err != nil {
		t.Fatal(err)
	}
	aw := audit.NewWriter(&preconditionAuditStore{Store: fs})
	override := audit.LockOverride{Project: "proj", Stack: "dev", Scope: "pr", Reason: "collision"}

	err = writeUnlockIntent(context.Background(), aw, "mallory", "owner/repo", "unlock-fixed", override)
	if !errors.Is(err, blob.ErrPreconditionFailed) {
		t.Fatalf("intent precondition failure must be returned, got %v", err)
	}
	for _, want := range []string{"force-unlock refused", "audit record could not be written", "no lock state was changed", "retry"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal must name the rule, failed value, and next step %q: %v", want, err)
		}
	}
	keys, err := fs.List(context.Background(), "audit/")
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 0 {
		t.Fatalf("the refused intent must not produce an audit entry: %v", keys)
	}
}

// TestPRForceUnlockQueueOnlyWritesCompletion closes the intent even when the
// target PR had no holder snapshot: a successful queue-only forced removal is
// still a completed override, not a permanently open intent.
func TestPRForceUnlockQueueOnlyWritesCompletion(t *testing.T) {
	root, s := lockRepo(t)
	now := time.Now().UTC().Format(time.RFC3339)
	queued := corelocks.Lock{
		Project: "proj", Stack: "dev", UpdatedAt: now,
		Queue: []corelocks.QueueItem{{PR: 8, RunID: "queued-run", Actor: "bob", EnqueuedAt: now}},
	}
	raw, err := json.Marshal(queued)
	if err != nil {
		t.Fatal(err)
	}
	lockDir := filepath.Join(root, ".reeve-state", "locks", "proj")
	if err := os.MkdirAll(lockDir, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(lockDir, "dev.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--pr", "8", "--force",
		"--actor", "mallory", "--reason", "remove abandoned queue entry")
	if err != nil {
		t.Fatalf("queue-only force removal: %v\n%s", err, out)
	}
	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder != nil || len(l.Queue) != 0 {
		t.Fatalf("PR 8's queue-only entry must be removed: holder=%+v queue=%+v", l.Holder, l.Queue)
	}

	fs, err := filesystem.New(filepath.Join(root, ".reeve-state"))
	if err != nil {
		t.Fatal(err)
	}
	keys, err := fs.List(context.Background(), "audit/")
	if err != nil {
		t.Fatal(err)
	}
	var intents, completions []audit.Entry
	for _, key := range keys {
		data, _, err := filesystem.ReadBytes(context.Background(), fs, key)
		if err != nil {
			t.Fatal(err)
		}
		var entry audit.Entry
		if err := json.Unmarshal(data, &entry); err != nil {
			t.Fatalf("decode %s: %v", key, err)
		}
		if entry.Op != "force_unlock" || entry.LockOverride == nil {
			continue
		}
		switch entry.Outcome {
		case "force_unlock_intent":
			intents = append(intents, entry)
		case "success":
			completions = append(completions, entry)
		}
	}
	if len(intents) != 1 || len(completions) != 1 {
		t.Fatalf("queue-only removal audit pair: intents=%d completions=%d, want 1 each", len(intents), len(completions))
	}
	completion := completions[0]
	if len(completion.LockOverride.Previous) != 0 {
		t.Fatalf("queue-only fixture must have no previous holder snapshot: %+v", completion.LockOverride.Previous)
	}
	if len(completion.Stacks) != 1 || completion.Stacks[0].Ref != "proj/dev" || completion.Stacks[0].Status != "force_unlocked" {
		t.Fatalf("completion must name the successfully changed stack: %+v", completion.Stacks)
	}
	if intents[0].RunID != completion.RunID+"-intent" {
		t.Fatalf("intent %q must pair with completion %q", intents[0].RunID, completion.RunID)
	}
}

// TestForceUnlockShowsHeldReason pins the operator surface: the force path
// prints the holder's recorded hold reason (outcome, run URL, audit key)
// and the validate-before-unlock instruction before clearing the lock.
func TestForceUnlockShowsHeldReason(t *testing.T) {
	root, s := lockRepo(t)
	setAdminOverride(t, root, "  admin_override:\n    allowed: [mallory]\n")
	acquire(t, s, "proj", "dev", 7)
	if err := s.RecordOutcome(context.Background(), "proj", "dev",
		corelocks.Holder{PR: 7, RunID: "r1"}, "failed",
		"https://ci.example/run/7", "audit/2026/11/12/r1.json"); err != nil {
		t.Fatal(err)
	}

	out, err := runReeve(t, "locks", "unlock", "proj/dev", "--force", "--actor", "mallory", "--reason", "state verified")
	if err != nil {
		t.Fatalf("unlock: %v\n%s", err, out)
	}
	for _, want := range []string{
		"overriding proj/dev holder PR #7",
		`outcome "failed"`,
		"https://ci.example/run/7",
		"audit/2026/11/12/r1.json",
		"validate the stack's real state",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("unlock output must surface the hold reason:\nwant: %s\ngot:  %s", want, out)
		}
	}
	l, _, err := s.Get(context.Background(), "proj", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if l.Holder != nil {
		t.Fatalf("the override must still clear the holder: %+v", l.Holder)
	}
}

// seedRunDiedHold builds the ambiguous hold: the apply STARTED (persistent
// hold) but the runner is gone - lease expired, no outcome recorded. A
// renderer of this state must say: hold started, lease expired, no outcome,
// run most likely died, validate before unlocking.
func seedRunDiedHold(t *testing.T, root string, s *blocks.Store) {
	t.Helper()
	acquire(t, s, "proj", "dev", 7)
	if err := s.MarkHeld(context.Background(), "proj", "dev", corelocks.Holder{PR: 7, RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	// Rewind the lease so the hold reads as an interrupted-then-died run.
	path := filepath.Join(root, ".reeve-state", "locks", "proj", "dev.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var l corelocks.Lock
	if err := json.Unmarshal(data, &l); err != nil {
		t.Fatal(err)
	}
	l.Holder.ExpiresAt = time.Now().Add(-2 * time.Hour).UTC().Format(time.RFC3339)
	out, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o600); err != nil {
		t.Fatal(err)
	}
}

func runDiedWords() []string {
	return []string{
		"hold started",
		"no outcome recorded",
		"run most likely died",
		"validate the stack's real state before unlocking",
	}
}

// TestRunDiedHoldRenderedInEverySurface pins the runner-killed hold
// rendering on each place a holder is shown: reeve locks list, explain, the
// admin force-unlock output, and the PR-scoped unlock paths (refusal without
// --force, override report with it).
func TestRunDiedHoldRenderedInEverySurface(t *testing.T) {
	root, s := lockRepo(t)
	seedRunDiedHold(t, root, s)
	setAdminOverride(t, root, "  admin_override:\n    allowed: [mallory]\n")

	// 1. reeve locks list.
	out, err := runReeve(t, "locks", "list")
	if err != nil {
		t.Fatalf("list: %v\n%s", err, out)
	}
	for _, want := range runDiedWords() {
		if !strings.Contains(out, want) {
			t.Fatalf("locks list must render the run-died state:\nwant: %s\ngot:\n%s", want, out)
		}
	}

	// 2. reve locks explain.
	out, err = runReeve(t, "locks", "explain", "proj/dev")
	if err != nil {
		t.Fatalf("explain: %v\n%s", err, out)
	}
	for _, want := range runDiedWords() {
		if !strings.Contains(out, want) {
			t.Fatalf("locks explain must render the run-died state:\nwant: %s\ngot:\n%s", want, out)
		}
	}

	// 3. The same removal WITHOUT --force is refused: a started hold is
	// released only on purpose, whatever its lease says. The refusal
	// renders the run-died state and names the --force command.
	out, err = runReeve(t, "locks", "unlock", "proj/dev", "--pr", "7", "--actor", "mallory", "--reason", "r")
	if err == nil {
		t.Fatalf("a non-forced removal must not release a started hold:\n%s", out)
	}
	for _, want := range append(runDiedWords(), "--force") {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the non-forced refusal must report the holder's state and the command:\nwant: %s\ngot:\n%s", want, err.Error())
		}
	}

	// 4. The same removal WITH --force succeeds and reports what was
	// overridden.
	out, err = runReeve(t, "locks", "unlock", "proj/dev", "--pr", "7", "--force", "--actor", "mallory", "--reason", "r")
	if err != nil {
		t.Fatalf("forced removal: %v\n%s", err, out)
	}
	for _, want := range runDiedWords() {
		if !strings.Contains(out, want) {
			t.Fatalf("the forced removal must report the overridden state:\nwant: %s\ngot:\n%s", want, out)
		}
	}

	// 5. The admin force-unlock path renders the recorded outcome (step 4
	// cleared the run-died hold; a fresh failed-apply hold takes its place).
	acquire(t, s, "proj", "dev", 8)
	if err := s.MarkHeld(context.Background(), "proj", "dev", corelocks.Holder{PR: 8, RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordOutcome(context.Background(), "proj", "dev", corelocks.Holder{PR: 8, RunID: "r1"}, "failed",
		"https://ci.example/run/9", "audit/2026/11/12/r2.json"); err != nil {
		t.Fatal(err)
	}
	out, err = runReeve(t, "locks", "unlock", "proj/dev", "--force", "--actor", "mallory", "--reason", "state verified")
	if err != nil {
		t.Fatalf("admin unlock: %v\n%s", err, out)
	}
	for _, want := range []string{
		"overriding proj/dev holder PR #8",
		`recorded outcome "failed"`,
		"https://ci.example/run/9",
		"audit/2026/11/12/r2.json",
		"validate the stack's real state before unlocking",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("the admin override must render the recorded outcome:\nwant: %s\ngot:\n%s", want, out)
		}
	}

	// 6. A refusal must word the refusal by the real state: a LIVE apply
	// (holder active, hold not started) is not a run-died hold.
	acquire(t, s, "proj", "dev", 9) // PR8's holder was cleared by step 5
	_, err = runReeve(t, "locks", "unlock", "proj/dev", "--pr", "9", "--actor", "mallory", "--reason", "r")
	if err == nil {
		t.Fatalf("removing a live apply's hold without --force must be refused")
	}
	if !strings.Contains(err.Error(), "most likely still running") || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("the live-apply refusal must word the real state and the clearing command: %v", err)
	}
	if strings.Contains(err.Error(), "most likely died") {
		t.Fatalf("a live apply must not be worded as a run-died hold: %v", err)
	}

	// 7. A LIVE started hold (no outcome) reads "in progress" on every
	// surface - the run-died wording is reserved for an expired lease -
	// and locks explain does not print an empty outcome line.
	_, err = runReeve(t, "locks", "unlock", "proj/dev", "--pr", "9", "--force", "--actor", "mallory", "--reason", "clear")
	if err != nil {
		t.Fatalf("clear PR 9: %v\n%s", err, out)
	}
	acquire(t, s, "proj", "dev", 10)
	if err := s.MarkHeld(context.Background(), "proj", "dev", corelocks.Holder{PR: 10, RunID: "r1"}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"locks", "list"},
		{"locks", "explain", "proj/dev"},
	} {
		out, err = runReeve(t, args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		for _, want := range []string{"apply is in progress", "lease expires"} {
			if !strings.Contains(out, want) {
				t.Fatalf("a live started hold must read in progress (%v):\nwant: %s\ngot:\n%s", args, want, out)
			}
		}
		if strings.Contains(out, "most likely died") {
			t.Fatalf("a live lease must not be worded as a run death (%v):\n%s", args, out)
		}
		if strings.Contains(out, `outcome: ""`) {
			t.Fatalf("locks explain must not print an empty outcome line (%v):\n%s", args, out)
		}
	}
}

// TestHolderSnapshotStartedHoldStaysActive: a started hold never lapses, so
// the audit snapshot reports it active past its lease and carries the hold
// state; an unstarted holder past its lease is inactive.
func TestHolderSnapshotStartedHoldStaysActive(t *testing.T) {
	t.Parallel()
	past := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	cases := []struct {
		name       string
		holder     corelocks.Holder
		wantActive bool
	}{
		{"started hold past lease", corelocks.Holder{PR: 7, ExpiresAt: past, HoldStarted: true, Outcome: "failed"}, true},
		{"unstarted holder past lease", corelocks.Holder{PR: 7, ExpiresAt: past}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := tc.holder
			snap := holderSnapshot(corelocks.Lock{Holder: &h}, "api", "prod")
			if snap.Active != tc.wantActive {
				t.Fatalf("Active = %v, want %v", snap.Active, tc.wantActive)
			}
			if snap.HoldStarted != h.HoldStarted || snap.Outcome != h.Outcome {
				t.Fatalf("snapshot hold state = %v/%q, want %v/%q", snap.HoldStarted, snap.Outcome, h.HoldStarted, h.Outcome)
			}
		})
	}
}
