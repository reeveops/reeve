# Design: config deprecations

## Context

`config.Load` strict-decodes each `.reeve/*.yaml` file into a schema struct.
Retired keys are handled in four different ways:

- `allow_unpinned_comment_approvals` is a struct field that
  `ApprovalRuleYAML` maps to `approval_binding`. Nothing is logged.
- `sinks:` is a struct field (`DeprecatedSinks`). The loader rejects it when
  set. The field's own comment says it loads with a warning.
- `slack:` is a struct field that the loader rejects when set. Older releases
  loaded it as one Slack channel.
- `apply.command` is not a field. `removedKeyHint` matches the text of the
  strict decoder's error.

`reeve migrate-config` has a rewrite for the first three.

## Decisions

### One table in `internal/config`

```go
type RetiredKind string

const (
    RetiredRenamed      RetiredKind = "renamed"
    RetiredRestructured RetiredKind = "restructured"
    RetiredRemoved      RetiredKind = "removed"
)

type RetiredKey struct {
    ConfigType  string      // shared, drift, notifications, ...
    Path        string      // dotted path, * matches any map key
    Kind        RetiredKind
    Replacement string      // new key or form, empty for removed
    Fix         string      // one sentence: what to write now
    Anchor      string      // anchor in docs/configuration.md
    Migrates    bool        // reeve migrate-config rewrites it
}
```

The initial table:

| Config type | Path | Kind | Replacement | Migrates |
| --- | --- | --- | --- | --- |
| `shared` | `approvals.default.allow_unpinned_comment_approvals` | `renamed` | `approval_binding` | yes |
| `shared` | `approvals.stacks.*.allow_unpinned_comment_approvals` | `renamed` | `approval_binding` | yes |
| `drift` | `sinks` | `renamed` | `channels` | yes |
| `notifications` | `slack` | `restructured` | `channels` list | yes |
| `shared` | `apply.command` | `removed` | none | yes, deletes the key |

`allow_unpinned_comment_approvals` is `renamed` even though a boolean became a
string. Both are scalars and the mapping is fixed: `true` is `standard` and
`false` is `strict_sha`. `restructured` is for a change of shape, where a
scalar, list or map became a different one of the three.

### An old key keeps its old meaning

A `renamed` or `restructured` key loads and does what it did in the release
that shipped it. A `restructured` key reaches only the values it always had.
With an old `approval_required: true|false` and a new
`approval_states: [required, not_required, prod_only]`, the old key still
means on or off. `prod_only` is available through the new key only.

For the `slack:` block, the loader builds the same single Slack channel that
`migrateLegacySlackToChannels` writes. Both call one shared function, so the
loaded channel and the migrated file cannot differ.

### Scan the YAML tree before the strict decode

`scanRetired(configType, root *yaml.Node) []RetiredFinding` walks the parsed
tree and matches each table path. A finding carries the table entry, the file
and the line number.

The loader runs the scan on every file before `strictDecode`:

1. No finding stops the load.
2. A `removed` key is dropped from the tree before the strict decode, so the
   decoder does not reject it as unknown.
3. Every finding is appended to
   `Config.DeprecationWarnings` and logged with `slog.Warn`, once per file and
   path.
4. The strict decode then runs as it does today. The old struct fields stay,
   so a `renamed` or `restructured` key decodes and takes effect.

The scan takes bytes, not a path. `trusted-config-source` loads config from
two revisions, and the scan runs on each source the same way.

`removedKeyHint` and the two hand-written rejections in the loader are
deleted. The scan replaces them.

### Both keys set

A file that sets an old key and its replacement in the same place fails to
load. reeve does not pick a winner. This is today's behavior for
`approval_binding`. `sinks:` with `channels:` and `slack:` with `channels:`
follow it.

### Empty values and file versions

An old key with an empty value (`slack:`, `slack: null`) sets nothing. It is
not a finding and not a conflict, and the file loads as it always did. A
`removed` key is the exception: it is reported and dropped even when empty,
because no schema field accepts it.

The `slack:` rewrite runs on a `notifications.yaml` of any version. A version
2 file that still has the block loads, and `reeve migrate-config` converts it.

The conflict error does not name `reeve migrate-config`. That command leaves a
file with both keys as it is, so the user has to delete the old key by hand.

### Message format

Warning for a `renamed` or `restructured` key:

```text
.reeve/drift.yaml:14: sinks is deprecated and is removed in reeve 2.0. Use channels. Run `reeve migrate-config`, or see https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
```

```text
.reeve/notifications.yaml:3: slack is deprecated and is removed in reeve 2.0. It keeps its old behavior. New options need the channels list. Run `reeve migrate-config`, or see https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
```

Warning for a `removed` key:

```text
.reeve/shared.yaml:22: apply.command was removed and has no effect. reeve runs the engine's own apply. Delete the key. It stops loading in reeve 2.0. Run `reeve migrate-config`, or see https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
```

The "Run `reeve migrate-config`" clause appears only when `Migrates` is true.
The docs base URL is one constant in `internal/config`.

No config value appears in either message. Only file, line and key names are
printed, so there is nothing for `internal/core/redact` to remove.

### `reeve lint`

`reeve lint` calls `config.ScanRetiredDir(root)` before `config.Load`. It
prints one block per finding across all files:

```text
.reeve/drift.yaml:14  sinks  (renamed, removed in reeve 2.0)
  use:  channels
  fix:  reeve migrate-config
  docs: https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
```

Then:

- Any findings: lint continues with its normal checks. The exit code is not
  affected.
- No findings: no output from this step.

Lint has no flag for this report. It adds no runtime behavior, so the
flag-and-config parity rule does not apply.

### `reeve migrate-config`

The existing rewrites stay as they are. A test walks the table and fails when:

- an entry has `Migrates` false,
- an entry with `Migrates` true has no rewrite that changes a fixture
  containing the key,
- an entry's `Anchor` has no matching row in `docs/configuration.md`.

A new retired key therefore cannot ship without its table entry, its rewrite
and its docs row.

### Rule for future changes

A change that renames, restructures or removes a released config key adds a
table entry in the same PR. The spec delta states this as a requirement.

## Alternatives considered

- **Keep per-key handling.** That is how `sinks:` ended up rejected while its
  own comment says it loads.
- **Stop the load on a `restructured` key.** The compatibility rule says no.
  An old config keeps working.
- **Give a `restructured` key the new options.** The rule says no. The old
  key keeps its old values and the new key carries the new ones.
- **A separate `reeve lint --deprecations` flag.** Not needed. The report is
  short and empty for an up-to-date config.

## Risks

- A warning on every run is noise for a team that cannot update yet. The
  warning is one line per key, and `reeve migrate-config` clears it.
- The scan and the strict decode both read each file. Config files are small,
  so the cost is not measurable.
