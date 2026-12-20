# Audit log - deltas

## ADDED Requirements

### Requirement: The audit log can be queried with read access only

`reeve audit list` and `reeve audit show <run-id>` MUST read audit entries
from the configured bucket with read access only. They MUST NOT need a VCS
token, an engine, or write access, and they MUST NOT write to the bucket.

#### Scenario: Read-only bucket credentials

- **GIVEN** bucket credentials that allow list and get only
- **AND** no VCS token and no engine binary
- **WHEN** an operator runs `reeve audit list`
- **THEN** the command prints the matching entries and exits 0
- **AND** no object in the bucket is created or changed

#### Scenario: Show one run

- **GIVEN** an entry at `audit/2026/12/01/run-42.json`
- **WHEN** an operator runs `reeve audit show run-42`
- **THEN** the command prints that entry

#### Scenario: Unknown run ID

- **WHEN** an operator runs `reeve audit show` with a run ID that has no entry
- **THEN** the command exits 1 and names the run ID

### Requirement: List filters entries and prints newest first

`reeve audit list` MUST filter by stack glob, operation, actor, PR, outcome,
break-glass, and a `started_at` time window. Different filters MUST combine
with AND, and repeated values of one filter with OR. Results MUST be sorted
by `started_at`, newest first, then by `run_id`.

#### Scenario: Stack glob and time window

- **GIVEN** apply entries for `network/prod` and `app/dev` over the last 10 days
- **WHEN** an operator runs `reeve audit list --stack 'network/*' --since 72h`
- **THEN** only `network/prod` entries started in the last 72 hours are printed
- **AND** the newest is printed first

#### Scenario: Break-glass only

- **WHEN** an operator runs `reeve audit list --break-glass`
- **THEN** only entries with a `break_glass` block are printed

### Requirement: Output formats

Both commands MUST support `--format table`, `json`, and `jsonl`, with
`table` as the default. `json` and `jsonl` MUST print entries as stored,
after redaction.

#### Scenario: JSON lines

- **WHEN** an operator runs `reeve audit list --format jsonl`
- **THEN** each line is one complete JSON entry, newest first

### Requirement: Unreadable entries fail closed

An entry that cannot be fetched, does not parse, or has no valid
`schema_version` is unreadable. Without `--allow-partial`, `reeve audit list`
MUST print no results, name each unreadable key, and exit non-zero. With
`--allow-partial`, it MUST print the readable results, name each skipped key
on stderr, and exit 0. A failed list call MUST exit non-zero in both modes.

#### Scenario: Corrupt entry

- **GIVEN** one entry in the window that is not valid JSON
- **WHEN** an operator runs `reeve audit list`
- **THEN** the command prints no results, names the key, and exits 1

#### Scenario: Corrupt entry with allow-partial

- **GIVEN** one entry in the window that is not valid JSON
- **WHEN** an operator runs `reeve audit list --allow-partial`
- **THEN** the other entries are printed
- **AND** stderr names the skipped key
- **AND** the command exits 0

### Requirement: Show fails on an unreadable entry

`--allow-partial` MUST apply to `reeve audit list` only. When the entry
`reeve audit show` targets is unreadable, `show` MUST name the key and exit
non-zero.

#### Scenario: Show an unreadable entry

- **GIVEN** the entry for `run-42` is not valid JSON
- **WHEN** an operator runs `reeve audit show run-42`
- **THEN** the command names the key and exits 1

### Requirement: Query output is redacted

Every value the query commands print, on stdout or stderr, MUST pass through
`internal/core/redact`.

#### Scenario: Secret in a stored reason

- **GIVEN** an entry whose break-glass justification contains a value that
  matches a built-in redaction rule, such as a GitHub token
- **WHEN** an operator runs `reeve audit show` in any format
- **THEN** the output does not contain the value

### Requirement: Audit schema v2 records trigger, approvals, gates, and plan digest

New audit entries MUST use `schema_version: 2`. A v2 entry MUST record its
trigger (`comment`, `merge`, or `cli`, plus the redacted command for a
comment). Each v2 stack MUST record the approvals counted by the approvals
gate and the gate results in evaluation order. It MUST also record the plan
digest when the run manifest has one. reeve MUST NOT rewrite an existing
entry.

#### Scenario: Comment-triggered apply

- **GIVEN** a stack approved by two reviewers
- **AND** a run manifest that records a plan digest for the stack
- **WHEN** `/reeve apply` applies it
- **THEN** the entry has `trigger.source: comment` and the command
- **AND** the stack lists both approvers, each gate result, and the plan digest

#### Scenario: Blocked gate

- **GIVEN** a stack whose checks gate fails
- **WHEN** `/reeve apply` runs
- **THEN** the stack's gate results end with the failed checks gate and its reason

#### Scenario: Manifest without a plan digest

- **GIVEN** a run manifest that records no plan digest for the stack
- **WHEN** `/reeve apply` applies it
- **THEN** the stack's entry has no plan digest
- **AND** `reeve audit show` prints "none" for it

### Requirement: v2 fields are redacted before write

Every string in a v2 field MUST pass through `internal/core/redact` before
the entry is written. This covers the trigger command, each gate reason, and
each approval field.

#### Scenario: Secret in a gate reason

- **GIVEN** a gate reason that contains a credential registered for the run
- **WHEN** the apply writes its audit entry
- **THEN** the stored entry does not contain the credential

### Requirement: Schema versions only add fields

A new `schema_version` MUST only add fields. It MUST NOT remove a field or
change what a field means. A change that adds audit fields MUST bump
`schema_version` by one and name its fields in this spec. The query commands
MUST read an entry whose version is newer than the binary knows. The
readable formats MUST print the fields the binary knows. `json` and `jsonl`
MUST keep every stored field. The command MUST write one stderr line that
names the highest version seen.

#### Scenario: Older binary, newer entry

- **GIVEN** an entry with `schema_version: 3` and a field this binary does not know
- **WHEN** an operator runs `reeve audit list --format json`
- **THEN** the entry is printed with the unknown field intact
- **AND** stderr says entries from a newer schema version exist
- **AND** the command exits 0

#### Scenario: Missing schema version

- **GIVEN** an entry with no `schema_version`
- **WHEN** an operator runs `reeve audit list`
- **THEN** the command prints no results, names the key, and exits 1

### Requirement: v1 entries stay readable

The query commands MUST read v1 entries. `reeve audit list` MUST print v1
and v2 entries together. `reeve audit show` in `table` format MUST print
"not recorded" for each v2 field of a v1 entry. `json` and `jsonl` MUST keep
`schema_version: 1` and add no v2 fields.

#### Scenario: Mixed versions in a list

- **GIVEN** a v1 entry and a v2 entry in the window
- **WHEN** an operator runs `reeve audit list`
- **THEN** both are printed

#### Scenario: Show a v1 entry

- **GIVEN** a v1 entry
- **WHEN** an operator runs `reeve audit show` with its run ID
- **THEN** the output shows "not recorded" for trigger, approvals, gates, and plan digest
