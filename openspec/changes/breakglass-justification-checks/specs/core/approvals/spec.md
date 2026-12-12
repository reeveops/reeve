# Approvals - deltas

## ADDED Requirements

### Requirement: Break-glass justification minimum length

A break-glass justification MUST have at least `min_length` characters after
trimming surrounding whitespace, counted as Unicode code points. The check MUST
run before any lock, credential, or engine call.

#### Scenario: A short honest reason passes the default

- **GIVEN** a `break_glass` block with no `justification` settings
- **WHEN** an authorized actor comments `/reeve breakglass "prod is down" apply`
- **THEN** the justification check passes and authorization proceeds

#### Scenario: A justification below the default is refused

- **GIVEN** a `break_glass` block with no `justification` settings
- **WHEN** an actor comments `/reeve breakglass "hotfix" apply`
- **THEN** the run is refused before any lock, credential, or engine call
- **AND** the refusal states the justification is 6 characters, the minimum is
  10, and asks for a real reason of at least 10 characters

### Requirement: Break-glass minimum length setting

`min_length` MUST default to 10. It MAY be set with
`break_glass.justification.min_length` or the `--justification-min-length`
flag; a flag value MUST replace the config value for that run. A value of 0
MUST disable the length check only. A negative value MUST fail config
validation.

#### Scenario: Length is disabled

- **GIVEN** `break_glass.justification.min_length: 0`
- **WHEN** an actor uses the justification `"x"`
- **THEN** the justification check passes

#### Scenario: The flag replaces the config value

- **GIVEN** `break_glass.justification.min_length: 30`
- **WHEN** `reeve run apply --break-glass --justification-min-length 12` runs
  with the justification `"prod is down"`
- **THEN** the justification check passes

#### Scenario: Negative minimum fails at load

- **GIVEN** `break_glass.justification.min_length: -1`
- **WHEN** the config loads
- **THEN** loading fails with an error naming `break_glass.justification.min_length`

### Requirement: Break-glass empty justification stays refused

An empty or whitespace-only justification MUST be refused whatever
`min_length` is set to.

#### Scenario: Whitespace-only with length disabled

- **GIVEN** `break_glass.justification.min_length: 0`
- **WHEN** the justification is only whitespace
- **THEN** the run is refused as an empty justification

### Requirement: Break-glass banned justifications (opt-in)

`break_glass.justification.banned` MAY list phrases that are refused as a whole
justification, and MUST be off by default. A justification MUST be refused when
it equals a banned phrase after both are lowercased, stripped of punctuation,
and have whitespace collapsed and trimmed. A justification that contains a
banned phrase among other words MUST NOT be refused by this rule. The banned
check MUST run before the length check.

#### Scenario: Off by default

- **GIVEN** a `break_glass` block with `min_length: 0` and no `banned` setting
- **WHEN** the justification is `"fix"`
- **THEN** the justification check passes

#### Scenario: A bare banned phrase is refused

- **GIVEN** `break_glass.justification.banned: default`
- **WHEN** the justification is `"  N/A. "`
- **THEN** the run is refused
- **AND** the refusal names the banned phrase `n/a` and asks for a real reason
  of at least the minimum length

#### Scenario: A banned word inside a real reason passes

- **GIVEN** `break_glass.justification.banned: default`
- **WHEN** the justification is `"fix the LB target group, prod is down"`
- **THEN** the justification check passes

#### Scenario: A custom list

- **GIVEN** `break_glass.justification.banned: ["see ticket"]`
- **WHEN** the justification is `"See ticket!"`
- **THEN** the run is refused naming the banned phrase `see ticket`

### Requirement: Break-glass banned list forms

`banned` MUST accept a list of phrases or the scalar `default`, which MUST
select the documented example list `because`, `n/a`, `na`, `needed`, `fix`,
`urgent`, `asap`. Any other scalar MUST fail config validation, and so MUST a
phrase that is empty after normalization. The `--justification-banned` flag
MUST accept the same forms and replace the config value for that run.

#### Scenario: An unknown scalar fails at load

- **GIVEN** `break_glass.justification.banned: strict`
- **WHEN** the config loads
- **THEN** loading fails with an error that names `default` and the list form

#### Scenario: A punctuation-only phrase fails at load

- **GIVEN** `break_glass.justification.banned: ["..."]`
- **WHEN** the config loads
- **THEN** loading fails with an error naming the empty phrase

### Requirement: Break-glass justification refusals fail closed

A justification refusal MUST stop the run before any lock, credential, engine
call, or audit intent entry, and the command MUST exit nonzero.

#### Scenario: No side effects on refusal

- **GIVEN** the default policy
- **WHEN** the justification is `"asap"`
- **THEN** no lock is acquired, no engine call runs, and no audit intent entry
  is written
- **AND** the command exits nonzero

### Requirement: Break-glass justification refusals are logged and commented

The same short message MUST appear as a structured CI log line and as a PR
comment, both passed through `internal/core/redact`. It MUST state what was
refused, the rule (empty, minimum length N, or banned phrase X), and the fix:
write a real reason of at least N characters and comment the command again. A
failed comment post MUST be logged and MUST NOT turn the refusal into a run.

#### Scenario: Refusal reaches log and comment

- **GIVEN** the default policy
- **WHEN** the justification is `"asap"`
- **THEN** the CI log has a `break-glass refused` line with `rule=min_length`,
  `min_length=10` and `length=4`
- **AND** the PR receives one comment with the same reason and fix

#### Scenario: The comment post fails

- **GIVEN** a justification that is refused
- **AND** posting the PR comment fails
- **WHEN** the refusal is handled
- **THEN** the post failure is logged and the run is still refused
