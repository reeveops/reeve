# Config delta

## ADDED Requirements

### Requirement: Retired keys are declared in one table

Every released config key that was renamed, restructured or removed MUST have
one entry in a single retired-key table. An entry names the config type, the
key path, the kind, the replacement and a docs anchor. It also says whether
`reeve migrate-config` rewrites the key.

The loader, `reeve lint` and `reeve migrate-config` MUST take retired-key
behavior from this table and from nowhere else.

#### Scenario: A new retired key without a docs row fails the build

- **GIVEN** a table entry whose anchor has no row in `docs/configuration.md`
- **WHEN** the tests run
- **THEN** the table test fails and names the entry

### Requirement: A change to a released key adds a table entry

A change that renames, restructures or removes a released config key MUST add
its table entry in the same change.

#### Scenario: An entry without a rewrite fails the build

- **GIVEN** a table entry that is not marked rewritable
- **WHEN** the tests run
- **THEN** the table test fails and names the entry

### Requirement: A renamed key loads and warns

A `renamed` key is one whose replacement has the same shape, or is a scalar
with a fixed value mapping. The loader MUST accept it, apply its value to the
replacement key, and log one warning per file and key path.

The warning MUST name the file, the line, the old key, the replacement, and
reeve 2.0 as the release that removes the old key. It MUST include the docs
link. It MUST name `reeve migrate-config` when the entry is rewritable.

The warning MUST NOT contain a config value.

#### Scenario: `sinks:` in drift.yaml

- **GIVEN** a `drift.yaml` that declares its channels under `sinks:`
- **WHEN** reeve loads the config
- **THEN** the load succeeds
- **AND** the channels are the ones listed under `sinks:`
- **AND** one warning says `sinks` is removed in reeve 2.0 and to use `channels`

#### Scenario: `allow_unpinned_comment_approvals` in shared.yaml

- **GIVEN** a rule with `allow_unpinned_comment_approvals: false`
- **WHEN** reeve loads the config
- **THEN** the rule's approval binding is `strict_sha`
- **AND** one warning names `approval_binding` as the replacement

#### Scenario: The same key in two rules

- **GIVEN** `allow_unpinned_comment_approvals` set on `approvals.default` and on one stack rule
- **WHEN** reeve loads the config
- **THEN** two warnings are logged, one per key path

### Requirement: An old key and its replacement together fail the load

A file that sets a `renamed` or `restructured` key and its replacement in the same place MUST
fail to load. reeve MUST NOT choose one of the two values.

#### Scenario: `sinks:` and `channels:` both set

- **GIVEN** a `drift.yaml` with both `sinks:` and `channels:`
- **WHEN** reeve loads the config
- **THEN** the load fails
- **AND** the error says to keep `channels` and delete `sinks`

### Requirement: A restructured key loads with its old behavior

A `restructured` key is one whose replacement has a different shape. The
loader MUST accept it and MUST give it the behavior it had in the release that
shipped it. The old key MUST NOT gain options that only the replacement has.

The loader MUST log one warning per file and key path. The warning MUST name
the file, the line, the old key, the replacement, reeve 2.0 as the removal
release, and the docs link. It MUST say that new options need the new key.

#### Scenario: `slack:` block in notifications.yaml

- **GIVEN** a `notifications.yaml` with a `slack:` block and no `channels:`
- **WHEN** reeve loads the config
- **THEN** the load succeeds
- **AND** the effective channels are the one Slack channel that `reeve migrate-config` writes for that block
- **AND** one warning says `slack` is removed in reeve 2.0 and names the `channels` list

#### Scenario: An old on/off key next to a new list of states

- **GIVEN** a retired boolean key whose replacement is a list of states
- **WHEN** a config sets the old key to `true`
- **THEN** the load succeeds and the setting is on, as before
- **AND** states that exist only in the replacement are not reachable through the old key

### Requirement: A removed key loads and has no effect

A `removed` key has no replacement. The loader MUST accept the file and MUST
ignore the key. It MUST log one warning per file and key path.

The warning MUST name the file, the line and the key. It MUST say the key has
no effect and what reeve does instead. It MUST name reeve 2.0 as the release
where the key stops loading, and include the docs link.

#### Scenario: `apply.command` in shared.yaml

- **GIVEN** a `shared.yaml` that sets `apply.command`
- **WHEN** reeve loads the config
- **THEN** the load succeeds
- **AND** apply runs the engine's own apply
- **AND** one warning says `apply.command` has no effect and to delete it

### Requirement: No retired key stops the load

A config that loaded in any earlier release MUST load. No table entry of any
kind makes the load fail before reeve 2.0.

#### Scenario: Every kind in one config

- **GIVEN** a config with `sinks:`, a `slack:` block and `apply.command`
- **WHEN** reeve loads the config
- **THEN** the load succeeds with three warnings

### Requirement: `reeve lint` reports every retired key

`reeve lint` MUST list every retired key in every `.reeve` file in one run.
Each finding MUST show the file, the line, the key, the kind, the replacement
or fix, and the docs link. It MUST show `reeve migrate-config` when the entry
is rewritable.

Every finding is a warning and MUST NOT change the lint exit code.

#### Scenario: Only keys that still load

- **GIVEN** a config whose only retired key is `sinks:`
- **WHEN** `reeve lint` runs
- **THEN** the finding is printed with `channels`, `reeve migrate-config` and the docs link
- **AND** lint runs its other checks and exits 0 when they pass

#### Scenario: Retired keys in two files

- **GIVEN** `sinks:` in `drift.yaml` and `apply.command` in `shared.yaml`
- **WHEN** `reeve lint` runs
- **THEN** both findings are printed
- **AND** lint runs its other checks and exits 0 when they pass

#### Scenario: An up-to-date config

- **GIVEN** a config with no retired keys
- **WHEN** `reeve lint` runs
- **THEN** the retired-key step prints nothing

### Requirement: `reeve migrate-config` rewrites retired keys

`reeve migrate-config` MUST rewrite every `renamed` and `restructured` key to
its replacement, and MUST delete every `removed` key.
A config rewritten by `reeve migrate-config` MUST load with no retired-key
warning for the keys it rewrote, and with the same effective settings.

#### Scenario: Rewrite then lint

- **GIVEN** a config with `sinks:` and `allow_unpinned_comment_approvals`
- **WHEN** `reeve migrate-config` runs and then `reeve lint` runs
- **THEN** lint reports no retired keys
- **AND** the effective channels and approval bindings are unchanged
