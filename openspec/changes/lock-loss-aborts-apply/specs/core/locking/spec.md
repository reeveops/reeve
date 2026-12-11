# Locking - deltas

## MODIFIED Requirements

### Requirement: A lock held by an apply never lapses on its own

Once an apply has STARTED (the hold is marked persistent), the lock is
released only by that run's successful completion or an explicit unlock:

- Lease expiry MUST NOT free the hold or let another PR acquire; the reaper
  MUST leave started holds untouched. Queue fairness is unaffected: blocked
  PRs queue behind the hold.
- Heartbeat refresh failures MUST NOT free the hold. They MUST be logged
  with the stack and the last successful refresh time. Heartbeat ownership
  loss (an explicit third-party unlock) remains the one abort path and keeps
  the existing interruption behavior.
- The holder PR owns its hold. Once the holding run has ended (it recorded
  an outcome, which ends its lease, or its lease ran out), the PR's next run
  MUST take the hold over and may apply. The takeover MUST NOT release the
  hold: it keeps the started hold and the recorded outcome until the new
  run records its own outcome or applies successfully. A same-PR run MUST
  be refused (ErrHeldBySamePR) only while another run of that PR holds a
  live lease.
- A run that stops before applying MUST NOT release a started hold. It
  ends its own lease and leaves the hold and its record in place.
- A PR-scoped unlock without `--force` MUST refuse a started hold, whatever
  its lease says. The refusal MUST reach the CI log and the PR comment.

The engine MUST NOT start until the hold is marked persistent: if marking
the hold fails, the apply MUST refuse before any engine call - the stack
errors with the reason, the acquired lock is released, and nothing is
applied.

A hold with a started hold and NO recorded outcome renders by lease state:
while the lease is LIVE the surfaces say the apply is in progress and when
the lease expires; once the lease has EXPIRED they say hold started, lease
expired at T, no outcome recorded, the run most likely died (runner killed),
and that the stack's real state MUST be validated before unlocking. The
runner-killed wording covers `reeve locks` list and explain, the other PR's
blocked message, the refresh blocked message, the admin force-unlock output,
and the PR-scoped unlock path with and without `--force`. PR comments name
the clearing command in the comment-parser form (`/reeve unlock
<project/stack> --force`); the `--pr` form is the CLI surface only, and
`reeve locks explain` prints the outcome line only when an outcome exists.

When the apply FAILS, runs PARTIALLY, or is INTERRUPTED, the lock stays held
and MUST record the reason: the holder PR, the recorded outcome
(`failed` | `partial` | `interrupted`), the time, the run URL, and the audit
record key. The record is retried within the detached deadline; if it still
fails, the run MUST log that the lock remains held with no recorded reason
and give the run URL (it MUST NOT claim the lock reverted to lease
semantics). Every surface meeting that lock MUST show the reason - another
PR's lock-gate refusal, the same-PR retry refusal, the `reeve locks`
list/explain output, and the force-unlock output all name the holder PR, the
outcome, and the pointers (run URL, audit record), and state that the
stack's real state MUST be validated before the lock is cleared. The
PR-scoped unlock paths (`UnlockPR` with and without `--force`) MUST word the
refusal by the recorded state and show the removed hold's status alongside
the removal. A failed or partial apply MUST log at error level, comment on
the PR, and add the held-lock fact with its pointers to the run's timeline
entry for the failed stack - all naming the exact command that clears the
hold once the state is validated. Engine failures include both a non-nil Go
error and an `ApplyResult.Error` returned with a nil Go error. The PR notice
and failed stack's timeline entry MUST use the detached terminal context when
the run context has been cancelled.

#### Scenario: A failed apply leaves the lock held with its reason

- **WHEN** an apply's engine call returns a Go error or an
  `ApplyResult.Error` with a nil Go error
- **THEN** the lock stays held by the failing run with outcome `failed`
  (or `partial` when earlier stacks succeeded), the run URL, the audit
  record key, and a timestamp
- **AND** the run logs at error level and comments on the PR naming the
  stack, the failure, that the lock is still held and why, and where the
  full detail is
- **AND** the lock is not re-taken or freed by the failing run

#### Scenario: Expiry and heartbeat failure never free a started hold

- **GIVEN** an apply that started its hold and a heartbeat whose every
  refresh fails (a CAS outage)
- **WHEN** far more than the lease duration passes
- **THEN** a second PR queues behind the held lock instead of acquiring
- **AND** the reaper leaves the started hold
- **AND** the heartbeat failure is logged with the stack and the last
  successful refresh time

#### Scenario: Everyone meeting the hold sees the reason

- **GIVEN** a lock held with a recorded outcome
- **WHEN** another PR's lock gate refuses, or `reeve locks` renders the
  lock, or the force-unlock path overrides it
- **THEN** each surface states the holder PR, the recorded outcome, and the
  run URL / audit record key
- **AND** each states that the stack's real state must be validated before
  the lock is cleared

#### Scenario: A hold that cannot be marked prevents the engine

- **WHEN** marking the apply hold persistent fails for a stack
- **THEN** the engine is not started and nothing is applied
- **AND** the stack errors saying the hold could not be marked and that
  nothing ran
- **AND** the acquired lock is released

#### Scenario: A runner-killed hold renders the ambiguous state

- **GIVEN** a hold that started with no recorded outcome and an expired
  lease
- **WHEN** the lock is displayed or encountered: `reeve locks` list/explain,
  another PR's blocked message, the refresh blocked message, the admin
  force-unlock output, the PR-scoped unlock path with and without `--force`
- **THEN** each renders: hold started, lease expired, no outcome recorded,
  the run most likely died, validate the stack before unlocking

#### Scenario: A live started hold reads in progress

- **GIVEN** a hold that started with no recorded outcome and a live lease
- **WHEN** the lock is displayed on any surface
- **THEN** it reads: hold started, lease expires T, no outcome recorded,
  the apply is in progress
- **AND** no surface words it as a run death

#### Scenario: The holder PR's next run takes over its hold

- **GIVEN** an earlier run of the PR whose hold recorded outcome `failed`
- **WHEN** another run of the same PR reaches the lock gate
- **THEN** the new run holds the lock and may apply
- **AND** the hold stays started with the recorded outcome until the new
  run records its own outcome or applies successfully

#### Scenario: A retry that stops before applying keeps the hold

- **GIVEN** a run of the holder PR that took over a failed hold
- **WHEN** a gate blocks it before the engine starts
- **THEN** the lock stays held by the PR with the started hold and the
  recorded outcome
- **AND** the PR's next run can take the hold over again

#### Scenario: A live run of the same PR refuses a second run

- **GIVEN** a run of the PR that holds the lock with a live lease
- **WHEN** another run of the same PR reaches the lock gate
- **THEN** the second run is refused with the holder run and its status
- **AND** the refusal says to wait for that run, then re-run `/reeve apply`

#### Scenario: Force-unlock mid-apply still aborts

- **GIVEN** an apply holding a stack with a live heartbeat
- **WHEN** the lock is force-unlocked mid-apply
- **THEN** the heartbeat reports the loss naming the observed state
- **AND** the engine context is cancelled and the stack fails with an abort
  message that states the lock was lost, when, the observed state, that
  resources may be partially applied, and that `/reeve preview` shows the
  current state
- **AND** the aborted operation leaves the lock in the state the unlock
  produced and does not re-acquire it
