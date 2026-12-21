# Query the audit log

Tracks [#196](https://github.com/reeveops/reeve/issues/196).

## Why

Every apply, refresh, and forced unlock writes a write-once entry to
`audit/{year}/{month}/{day}/{run-id}.json` in the user's bucket. Nothing in
reeve reads those entries back. To answer "who applied prod last week?" an
operator has to list the bucket and open JSON files by hand.

The entries also leave out what an auditor needs most. An entry says that an
apply ran and how it ended. It does not say what started it, who approved
each stack, which gates passed, or which reviewed plan was applied.

## What changes

- **`reeve audit list`** prints matching entries, newest first. Filters:
  stack glob, operation, actor, PR, outcome, break-glass, and a time window.
- **`reeve audit show <run-id>`** prints one entry in full.
- **Output formats:** `table` (default), `json`, and `jsonl`.
- **Read-only access:** both commands need read access to the bucket only.
  They need no VCS token, no engine, and no write access.
- **Fail closed on bad entries:** an entry that cannot be read or parsed
  makes the command exit non-zero, unless `--allow-partial` is set.
- **Redaction:** all output goes through `internal/core/redact`.
- **Audit schema v2:** new entries record the trigger. Per stack they record
  the counted approvals, the gate results, and the plan digest.
- **v1 entries** stay readable. The query commands show their v2 fields as
  "not recorded". reeve never rewrites an existing entry.
- **Schema version rules:** a new version only adds fields, and an older
  binary still reads newer entries.

## Scope

In scope: the two query commands, the schema v2 writer, and reading v1 and
v2 entries.

Out of scope:

- Retention. Audit retention stays a bucket lifecycle policy
  (`docs/self-hosting.md`).
- A PR command. `reeve audit` is an operator command, like `reeve locks`.
- Querying run artifacts, drift results, or lock state.

## Dependencies

- The plan digest comes from the digest-binding tasks of plan locking
  (`openspec/changes/plan-locking/`). Plan locking itself is in the code.
  Digest binding is not. Until it ships, no manifest records a digest and v2
  entries record none. The query commands show "none" for a v2 stack with no
  digest, and "not recorded" for a v1 entry.
- Four open changes add audit fields: `trusted-config-source`,
  `fork-preview-authorization`, `plan-locking`, and `approval-chain`. Each
  follows the schema version rules in `design.md` when it ships.

## Security-sensitive paths

- `internal/core/approvals/`: `Resolution` gains the list of counted
  approvals. Counting logic does not change.
- `internal/core/redact/`: every output path of the new commands goes
  through the redactor.

## Impact

- `internal/audit` gains `Reader` and `Query`.
- New command `cmd/reeve/audit.go`.
- `internal/audit.Entry` and `Stack` gain v2 fields. `SchemaVersion`
  becomes `2`.
- `internal/run/apply.go`, `internal/run/refresh.go`, and
  `cmd/reeve/locks.go` fill the new fields.
- New capability spec `openspec/specs/audit/spec.md`.
- Docs: new `docs/audit.md`. `docs/break-glass.md` and `docs/self-hosting.md`
  link to it.
