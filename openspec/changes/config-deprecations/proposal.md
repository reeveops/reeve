# config-deprecations

## Why

reeve's compatibility rule is that a config written for an older release keeps
working. A changed key still loads in its old form and warns that it goes away
in reeve 2.0.

This holds when the replacement has a different shape too. Take an old
`approval_required: true` and a new `approval_states: [required, prod_only]`.
The old key keeps loading and keeps doing exactly what it did: on or off. It
does not gain the new states. A user who wants those writes the new key.

Today the rule is applied by hand, one key at a time, and the four retired
keys disagree:

| Old key | Change | Today | Follows the rule |
| --- | --- | --- | --- |
| `allow_unpinned_comment_approvals` in `shared.yaml` | replaced by `approval_binding` | loads, no warning | no: nothing says it goes away |
| `sinks:` in `drift.yaml` | renamed to `channels:` | fails to load | no: a rename has to load and warn |
| `slack:` block in `notifications.yaml` | replaced by the `channels:` list | fails to load | no: the old block has to keep working |
| `apply.command` in `shared.yaml` | removed, no replacement | fails to load | no: an old config has to keep loading |

`reeve lint` reports none of them. It either loads the old key silently or
stops at the first load error. A user has no command that lists every
old-style key in a config and how to update each one.

## What

1. **One table of retired keys.** Each entry names the file type, the key
   path, the kind of change, the replacement, a docs link, and whether
   `reeve migrate-config` rewrites it. The loader, `reeve lint` and
   `reeve migrate-config` all read this table.
2. **Three kinds, one load behavior each.**

   | Kind | Meaning | At load |
   | --- | --- | --- |
   | `renamed` | new key, same shape, or a scalar with a fixed value mapping | loads, works as before, warns once |
   | `restructured` | the replacement has a different shape | loads, works as before with the old key's own values, warns once |
   | `removed` | no replacement | loads, the key has no effect, warns once and says so |

3. **The warning.** A `renamed` or `restructured` key logs one warning per
   file and key. It names the old key, the new key, reeve 2.0 as the removal
   release, `reeve migrate-config`, and the docs link. For a `restructured`
   key it also says the new options need the new key.
4. **`sinks:` and the `slack:` block load again.** `sinks:` maps onto
   `channels:`. The `slack:` block gives the one Slack channel it always
   gave. Both warn. Setting an old key and its replacement together stays an
   error.
5. **`reeve lint` reports old-style keys.** It lists every retired key in
   every file in one pass, with the replacement, the fix command and the docs
   link. Every finding is a warning. None changes the lint exit code.
6. **`reeve migrate-config` covers the table.** Every `renamed` and
   `restructured` entry has a rewrite. The three existing rewrites already
   cover today's table.
7. **One docs section.** `docs/configuration.md` gets a "Retired keys"
   section with one row per table entry. Every message links to it.

## Scope

- `internal/config`: the retired-key table, a scan over the parsed YAML tree,
  load behavior per kind, `Config.DeprecationWarnings`.
- `internal/config/schemas`: keep the alias fields for `renamed` keys.
- `cmd/reeve`: `reeve lint` prints the report.
- `internal/config/migrate.go`: a test ties every table entry to its rewrite.
- `docs/configuration.md`, `docs/drift.md`, `docs/pull-requests.md`.

Out of scope:

- New flags or config keys. The report is part of `reeve lint` and has no
  switch.
- Audit entry schema versions. `audit-query` covers those.
- Removing any key. Removal happens in reeve 2.0 and gets its own change.

## Impact

- No config that loads today stops loading.
- A `drift.yaml` that uses `sinks:` fails today and loads after this change.
- A `notifications.yaml` with a `slack:` block fails today and loads after
  this change.
- A `shared.yaml` with `apply.command` fails today and loads after this
  change. The key has no effect, and the warning says reeve runs the engine's
  own apply.
- A config that uses any retired key logs a warning on every run until the
  key is updated.
- `reeve lint` exits 0 with warnings for retired keys.
