# Design

## Reading entries

`internal/audit` gains a `Reader` beside the `Writer`. It uses only the
read surface of `blob.Store`: list and get. It never calls the CAS probe,
because the probe writes an object, and the query commands must work with
read-only bucket credentials.

The key layout is date-partitioned: `audit/YYYY/MM/DD/<run-id>.json`. The
reader picks prefixes from the time window, in UTC:

| Window | Prefixes listed |
| --- | --- |
| `--since` and `--until` | each day from the `--since` day to the `--until` day |
| `--since` only | each day from the `--since` day to tomorrow, to allow for clock skew |
| `--until` only | `audit/` |
| none | `audit/` |

The `started_at` filter then applies to every listed entry. A key outside that layout
is ignored, so other objects under the prefix do not break a query.

`reeve audit show <run-id>` has no date, so it lists `audit/` and matches
keys whose base name is `<run-id>.json`. No match exits 1 and names the run
ID. More than one match exits 1 and names every key. Write-once keys make a
second match very unlikely, but the command must not choose one silently.

## Filters

| Flag | Matches | Repeatable |
| --- | --- | --- |
| `--stack <glob>` | any `stacks[].ref` (doublestar, like approval rules) | yes, OR |
| `--op <op>` | `op` exactly | yes, OR |
| `--actor <login>` | `actor`, case-insensitive | yes, OR |
| `--pr <n>` | `pr` | yes, OR |
| `--outcome <outcome>` | `outcome` exactly | yes, OR |
| `--break-glass` | entries with a `break_glass` block | no |
| `--since <time>` | `started_at` at or after | no |
| `--until <time>` | `started_at` before | no |

Different flags combine with AND. `--since` and `--until` take RFC 3339 or a
duration back from now (`72h`). The clock is injectable for tests. A
`--stack` match returns the whole entry, not only the matching stacks.

Values for `--op` and `--outcome` are not checked against a fixed list.
Today's writers use `apply`, `refresh`, and `force_unlock`, and outcomes such
as `break_glass_intent`. A closed list rejects entries written by a newer
reeve.

## Order and output

Entries sort by `started_at`, newest first, then by `run_id` so the order is
stable.

- `table`: one line per entry: started, run ID, op, actor, PR, outcome,
  stack count, and a break-glass marker.
- `json`: one JSON array.
- `jsonl`: one entry per line.
- `show` prints one entry: a readable block for `table`, the entry for
  `json` or `jsonl`.

JSON output is the stored entry after redaction, including fields this
binary does not know. A v1 entry keeps `schema_version: 1` and has no v2
fields, so a script can tell "not recorded" from "none" by the version. The
readable formats print "not recorded" for each v2 field of a v1 entry.

## Unreadable entries

An entry is unreadable when the get fails, the JSON does not parse, or
`schema_version` is missing or less than 1. A version newer than the binary
knows is readable. See "Schema versions" below. Without `--allow-partial`, the command
prints no results, names each unreadable key on stderr, and exits 1. An
audit tool that silently drops records hides records that someone damaged on
purpose. With `--allow-partial`, the command prints the
readable results, names each skipped key on stderr, and exits 0.

A failed list call is never partial. It always exits 1.

`--allow-partial` applies to `list` only. `show` targets one entry, so a
partial result has nothing to print. When that entry is unreadable, `show`
names the key and exits 1.

## Redaction

Redaction happens twice.

At write, every string in a v2 field goes through the run's redactor before
the entry is stored. That covers the trigger command, each gate reason, and
each approval field. `gatesToTrace` copies gate reasons unredacted today, so the
writer redacts them itself. The run's redactor knows the credential values
registered during that run. This is the main defence.

At read, the commands use `run.BuildRedactor` and pass every output string
through it: table cells, JSON values, and stderr messages. reeve has no
configurable redaction patterns. `run.BuildRedactor` applies the built-in
credential rules, and a query registers no runtime credential values. Read
redaction therefore catches only values that match a built-in rule, such as
a GitHub token. It covers entries written before a rule was added.

## Schema v2

`SchemaVersion` becomes `2`. All new fields are additive.

### Schema versions

The audit log is write-once and must stay readable for as long as the
bucket keeps it. Three rules follow.

1. A new version only adds fields. No version removes a field or changes
   what a field means.
2. Every change that adds audit fields bumps `schema_version` by one and
   names its fields in `openspec/specs/audit/spec.md`. The reader uses that
   list to print "not recorded" for fields newer than the entry. The open
   changes that add audit fields (`trusted-config-source`,
   `fork-preview-authorization`, `plan-locking`, `approval-chain`) follow
   this rule when they ship.
3. An entry with a version newer than the binary knows is readable. The
   readable formats print the fields the binary knows. JSON output keeps
   every stored field. The command writes one stderr line that says newer
   entries exist and names the highest version seen.

Rule 3 keeps an operator's older binary working after CI moves to a newer
reeve. It is safe because of rule 1: an older reader never misreads a field.
No migration rewrites old entries. The comment on `audit.SchemaVersion`
that says a bump needs a migration is replaced with these rules.

```json
{
  "schema_version": 2,
  "trigger": { "source": "comment", "command": "/reeve apply --refresh" },
  "stacks": [
    {
      "ref": "network/prod",
      "approvals": [
        { "approver": "alice", "source": "pr_review", "commit_sha": "<full sha>" }
      ],
      "gates": [
        { "gate": "approvals", "outcome": "pass", "reason": "2/2 approvals" }
      ],
      "plan_digest": "sha256:<hex>"
    }
  ]
}
```

- `trigger.source` is `comment`, `merge`, or `cli`. `trigger.command` is the
  parsed, redacted reeve command for a comment trigger, and empty otherwise.
- `approvals` lists the approvals the approvals gate counted. To provide
  this, `approvals.Resolution` gains `Counted []Approval`. The counting does
  not change. An approval that did not count is not listed. Its reason
  already shows on the gate trace.
- `gates` is the `preconditions.Result` trace in evaluation order. Fail-fast
  stops the trace at the first failure, so gates after it are absent, not
  `skipped`. Overridden gates stay in `break_glass.overridden_gates`.
- `plan_digest` is the digest from the run manifest. It is empty when plan
  locking is off or the manifest recorded no digest. No manifest records a
  digest until the digest-binding tasks of `plan-locking` ship.

A writer from this change writes v2 only. A v1 entry in the bucket stays as
it is.

## Commands

`cmd/reeve/audit.go` adds `reeve audit list` and `reeve audit show`. They
load config to find the bucket, open it with `blob/factory`, and build the
reader. They do not create a VCS client, an engine, or credentials other
than the blob credentials.

## Decision: flags without config keys

AGENTS.md asks for a config key with every CLI flag that sets runtime
behavior. The filters are per-query arguments, not behavior, so they get no
config key. `--format` and `--allow-partial` also get no config key. Output
format is a choice for each invocation. A repository default that skips
unreadable entries weakens fail-closed behavior. The review of `6048edc`
agreed with this choice.
