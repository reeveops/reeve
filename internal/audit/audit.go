// Package audit writes append-only audit log entries. One JSON file per
// run at audit/{year}/{month}/{day}/{run-id}.json. Write-once: entries
// are created with If-None-Match so the same run-id can never overwrite.
// Retention is NOT configured in reeve: shared.yaml's retention.max_age
// prunes run artifacts only. Audit retention is a bucket lifecycle policy -
// see docs/self-hosting.md.
package audit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/reeveops/reeve/internal/blob"
)

// Schema version lives in every entry. Bumping requires a migration.
const SchemaVersion = 1

// Entry is one audit record. All fields are JSON-serializable; never
// contains plan bodies or secrets.
type Entry struct {
	SchemaVersion int     `json:"schema_version"`
	RunID         string  `json:"run_id"`
	Op            string  `json:"op"` // preview | apply | drift
	StartedAt     string  `json:"started_at"`
	FinishedAt    string  `json:"finished_at"`
	Actor         string  `json:"actor"` // user login triggering the run
	PR            int     `json:"pr,omitempty"`
	CommitSHA     string  `json:"commit_sha,omitempty"`
	Repo          string  `json:"repo,omitempty"`    // "owner/name"
	RunURL        string  `json:"run_url,omitempty"` // CI run URL for this entry
	Outcome       string  `json:"outcome"`           // "success" | "failed" | "blocked"
	Stacks        []Stack `json:"stacks"`
	// DurationMS is FinishedAt - StartedAt in milliseconds.
	DurationMS int64 `json:"duration_ms"`
	// BreakGlass is present only for emergency-override runs. The whole
	// entry is already write-once (immutable); this block makes the
	// override loud and self-describing.
	BreakGlass *BreakGlass `json:"break_glass,omitempty"`
	// LockOverride is present only for forced lock releases (admin
	// force-unlock, or a --pr --force removal). Like BreakGlass it is
	// written as intent BEFORE the mutation, so a force-unlock can never
	// happen without a durable record naming the actor, the stack, and the
	// previous holder.
	LockOverride *LockOverride `json:"lock_override,omitempty"`
}

// BreakGlass records the emergency-override context of a run: who forced
// it, why, which source authorized them, what was overridden, and whether
// the authorizing config/CODEOWNERS was modified in the same PR (self-add
// is allowed by design - this flag is the loud counterweight).
type BreakGlass struct {
	Justification string `json:"justification"`
	// AuthorizedVia names the source that granted: internal_list |
	// codeowners | anyone.
	AuthorizedVia string `json:"authorized_via"`
	// OverriddenGates lists gates that would have failed but were
	// overridden (e.g. "approvals", "not_in_freeze").
	OverriddenGates []string `json:"overridden_gates,omitempty"`
	// AuthorizingConfigModified is true when the PR itself modified the
	// break-glass config or a CODEOWNERS file.
	AuthorizingConfigModified bool `json:"authorizing_config_modified"`
	// AuthorizingPathsModified lists which authorizing paths were touched.
	AuthorizingPathsModified []string `json:"authorizing_paths_modified,omitempty"`
}

// Stack is the per-stack record inside an entry. Counts only; no plan bodies.
type Stack struct {
	Ref        string `json:"ref"` // "project/stack"
	Env        string `json:"env"`
	Status     string `json:"status"`
	Add        int    `json:"add"`
	Change     int    `json:"change"`
	Delete     int    `json:"delete"`
	Replace    int    `json:"replace"`
	DurationMS int64  `json:"duration_ms,omitempty"`
	Error      string `json:"error,omitempty"` // short error message only
}

// HolderSnapshot states what a lock override cleared: which stack, whose
// holder (PR, run, actor), and whether the cleared lease was still active -
// the difference between pruning a dead reservation and killing a live
// apply.
type HolderSnapshot struct {
	Project   string `json:"project"`
	Stack     string `json:"stack"`
	PR        int    `json:"pr"`
	RunID     string `json:"run_id,omitempty"`
	Actor     string `json:"actor,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	// HoldStarted and Outcome copy the holder's started-hold state: a
	// started hold never lapses, so Active stays true past ExpiresAt.
	HoldStarted bool   `json:"hold_started,omitempty"`
	Outcome     string `json:"outcome,omitempty"`
	Active      bool   `json:"active"`
}

// LockOverride records a forced lock release: the admin force-unlock
// (`locks unlock project/stack --force`, gated by locking.admin_override)
// and the PR-scoped `--pr N --force` removal - including what a `/reeve
// unlock --force` comment dispatches. Scope names the authorization shape:
// "admin" | "pr".
type LockOverride struct {
	Project  string           `json:"project,omitempty"` // single-stack scope
	Stack    string           `json:"stack,omitempty"`   // single-stack scope
	Previous []HolderSnapshot `json:"previous,omitempty"`
	// PromotedPR is the queue entry the override promoted, if any.
	PromotedPR int    `json:"promoted_pr,omitempty"`
	Reason     string `json:"reason,omitempty"` // already redacted by the caller
	Scope      string `json:"scope"`
}

// Writer persists entries to blob.
type Writer struct {
	store blob.Store
	Now   func() time.Time

	// cas verifies that the backend really enforces If-None-Match. The
	// write-once guarantee this package advertises is exactly that
	// precondition; without the probe it was inherited from whatever else
	// happened to run first (in practice the lock store), not checked.
	cas blob.CASProbe
}

// NewWriter returns a Writer.
func NewWriter(s blob.Store) *Writer {
	return &Writer{store: s, Now: time.Now}
}

// Write stores an entry write-once at the audit/YYYY/MM/DD/run-id.json
// key. If the key already exists (another writer beat us), returns
// blob.ErrPreconditionFailed.
func (w *Writer) Write(ctx context.Context, e Entry) error {
	// Refuse to claim write-once on a backend that does not enforce it.
	if err := w.cas.Ensure(ctx, w.store); err != nil {
		return fmt.Errorf("audit: %w", err)
	}
	if e.SchemaVersion == 0 {
		e.SchemaVersion = SchemaVersion
	}
	started, err := time.Parse(time.RFC3339, e.StartedAt)
	if err != nil {
		return fmt.Errorf("audit: invalid started_at %q: %w", e.StartedAt, err)
	}
	key := fmt.Sprintf("audit/%04d/%02d/%02d/%s.json",
		started.Year(), int(started.Month()), started.Day(), e.RunID)

	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return err
	}
	_, err = w.store.PutIfMatch(ctx, key, bytes.NewReader(data), "") // "" = absent
	return err
}
