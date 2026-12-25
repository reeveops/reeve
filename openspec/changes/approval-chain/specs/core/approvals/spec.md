# Approvals - deltas

## ADDED Requirements

### Requirement: An approval chain decides who may act

`approvals.chain` MUST decide who may dispatch `/reeve` commands and whose
`/reeve approve` comments count. It MUST accept a preset name or a non-empty
list of sources, and MUST default to `standard` when omitted.

The presets MUST be:

- `standard`: `codeowners`, `reeve_config`, `write`
- `reeve_config_first`: `reeve_config`, `codeowners`, `write`
- `codeowners`: `codeowners`

The sources MUST be `codeowners`, `reeve_config`, `write`, `maintain`,
`admin`, and `associations`.

#### Scenario: Default chain

- **GIVEN** no `approvals.chain`
- **WHEN** a command is authorized
- **THEN** the chain is `codeowners`, `reeve_config`, `write`
- **AND** the trace says the chain is `standard` by default

#### Scenario: The codeowners preset is CODEOWNERS only

- **GIVEN** `approvals.chain: codeowners`
- **AND** CODEOWNERS names no owner for the stack's changed files
- **WHEN** a command is authorized
- **THEN** the actor is denied for that stack
- **AND** no write-access or association check is made

#### Scenario: Custom chain

- **GIVEN** `approvals.chain: [reeve_config, codeowners, maintain]`
- **WHEN** a command is authorized
- **THEN** the sources are consulted in that order

### Requirement: Invalid chains fail at load

An unknown preset, an unknown or repeated source, or an empty list MUST fail
config load, naming the key, the value, and the accepted names. The CLI flag
`--approval-chain` MUST accept and validate the same values.

#### Scenario: Unknown source

- **GIVEN** `approvals.chain: [codeowners, owners]`
- **WHEN** configuration loads
- **THEN** load fails, naming `approvals.chain`, `owners`, and the accepted
  source names

### Requirement: The first source that names anyone decides

For each actor and target stack, reeve MUST walk the chain in order. A list
source (`codeowners`, `reeve_config`) that names nobody for the stack MUST be
skipped. The first source that names anyone MUST decide, and the actor is
authorized only if that source includes them. `write`, `maintain`, `admin`,
and `associations` MUST always decide. If every source is skipped, the actor
MUST be denied.

#### Scenario: CODEOWNERS decides under standard

- **GIVEN** the `standard` chain and a CODEOWNERS rule giving
  `payments/` to `@org/payments`
- **AND** a PR that changes files in `payments/` for stack `payments/prod`
- **WHEN** `@bob`, who has write access but is not in `@org/payments`,
  comments `/reeve apply`
- **THEN** the apply is refused for `payments/prod`
- **AND** the trace says `codeowners` decided and `@bob` is not an owner

#### Scenario: Reeve config decides when CODEOWNERS is silent

- **GIVEN** the `standard` chain, no CODEOWNERS rule matching the stack's
  changed files, and `approvers: ["@org/infra"]` for the stack
- **WHEN** a member of `@org/infra` without write access comments
  `/reeve apply`
- **THEN** the command is authorized for that stack
- **AND** the trace says `codeowners` was skipped and `reeve_config` decided

#### Scenario: Reeve config first

- **GIVEN** the `reeve_config_first` chain, a CODEOWNERS owner `@carol`, and
  stack approvers `["@dave"]`
- **WHEN** `@carol` comments `/reeve apply`
- **THEN** the command is refused for that stack because `reeve_config`
  decided

#### Scenario: Write access is the fallback

- **GIVEN** the `standard` chain, no CODEOWNERS match, and no approvers
- **WHEN** an org member with only read access comments `/reeve apply`
- **THEN** the command is refused, naming the actor, the observed level, and
  the `write` source

#### Scenario: A custom chain with no fallback

- **GIVEN** `approvals.chain: [codeowners]` and no CODEOWNERS match for the
  stack
- **WHEN** an admin comments `/reeve apply`
- **THEN** the command is refused for that stack
- **AND** the trace says every source was skipped

#### Scenario: Association-only behavior

- **GIVEN** `approvals.chain: [associations]` and the default
  `allowed-associations`
- **WHEN** an org member without repository access comments `/reeve apply`
- **THEN** the command is authorized, as it is without this change

### Requirement: Each source names its actors

`codeowners` MUST name the owners of the PR's changed files in the stack,
by the last matching CODEOWNERS rule per file. `reeve_config` MUST name the
stack's effective `approvers`, as approval counting resolves them.
`associations` MUST check `author_association` against
`allowed-associations`.

#### Scenario: Owners across several files

- **GIVEN** a stack whose changed files are owned by `@alice` and `@org/db`
- **WHEN** a member of `@org/db` comments `/reeve apply`
- **THEN** `codeowners` decides and authorizes the actor

### Requirement: Permission sources read the permission flags

`write`, `maintain`, and `admin` MUST take the actor's level from the
collaborator-permission `user.permissions` flags: `admin` as admin,
`maintain` as maintain, `push` as write, and anything less below every
level. `role_name` MUST be recorded but never used as the level.

#### Scenario: A custom role maps through its base role

- **GIVEN** the chain reaches `write`
- **AND** the actor holds a custom role whose flags carry `push: true`
- **WHEN** the actor comments `/reeve apply`
- **THEN** the level is `write` and the trace records the `role_name`

### Requirement: A source that cannot be evaluated denies

A source that cannot be evaluated MUST deny the actor for that stack and stop
the walk. It MUST NOT be skipped. The denial MUST name the source, the stack,
and what failed.

#### Scenario: Team expansion fails

- **GIVEN** the `standard` chain and a CODEOWNERS owner `@org/payments`
- **AND** the team cannot be expanded
- **WHEN** an actor comments `/reeve apply`
- **THEN** the command is refused for that stack, naming `codeowners` and the
  team expansion failure
- **AND** `reeve_config` and `write` are not consulted

#### Scenario: Permission lookup fails

- **GIVEN** the chain reaches `write`
- **AND** the collaborator-permission API errors or returns no
  `user.permissions` object
- **WHEN** an actor comments `/reeve apply`
- **THEN** the command is refused, naming `write` and what the response
  carried

### Requirement: The PR cannot change its own chain inputs

`approvals.chain` and the `approvers` lists MUST be read from the PR's base
commit. CODEOWNERS MUST be read from the latest commit of the default branch.
None of them may be read from the PR HEAD.

#### Scenario: A PR adds its author's friend to CODEOWNERS

- **GIVEN** a PR that adds `@mallory` to a CODEOWNERS rule for its stack
- **WHEN** `@mallory` comments `/reeve apply`
- **THEN** authorization uses the default branch's CODEOWNERS, without
  `@mallory`

### Requirement: Commands and comment approvals are authorized per stack

A command MUST act only on target stacks the actor is authorized for. Other
targets MUST be refused with the trace, and authorized targets MUST proceed.
A `/reeve approve` comment MUST count toward a stack only when its author is
authorized for that stack. `/reeve help` MUST NOT be gated by the chain.
`/reeve breakglass` MUST be authorized by `break_glass.authorized` and MUST
NOT consult the chain. `allowed-associations` MUST remain the dispatch
prefilter with unchanged defaults and messages.

#### Scenario: Partly authorized apply

- **GIVEN** an actor authorized for `api/dev` but not `api/prod`
- **WHEN** the actor comments `/reeve apply` on a PR affecting both
- **THEN** `api/dev` proceeds through its remaining gates
- **AND** `api/prod` is refused with the chain trace

#### Scenario: Comment approval from an unauthorized commenter

- **GIVEN** the `standard` chain and stack approvers `["@org/infra"]`
- **WHEN** a commenter outside `@org/infra` posts `/reeve approve`
- **THEN** the approval does not count for that stack
- **AND** the approval trace names `reeve_config` as the deciding source

#### Scenario: Break-glass is unchanged

- **GIVEN** an actor granted by `break_glass.authorized`
- **AND** the collaborator-permission API is unavailable
- **WHEN** the actor comments `/reeve breakglass` with a justification
- **THEN** break-glass authorization proceeds without the chain

### Requirement: Every denial is logged and commented

Every chain denial, including an ignored `/reeve approve`, MUST appear in
both the CI log and the PR comment, through redaction. Both MUST state the
actor, the stack, the deciding or failed source, the reason, and one next
step. The message MUST be short: one line per stack, with the full walk in
`/reeve explain`.

#### Scenario: Denied by reeve config

- **GIVEN** the `standard` chain and stack approvers `["@org/infra"]`
- **WHEN** `@alice`, outside `@org/infra`, comments `/reeve apply`
- **THEN** the PR comment and the CI log both say `@alice` is not authorized
  for the stack because `reeve_config` decided and `@alice` is not in
  `@org/infra`
- **AND** both name the next step: be added to the stack's `approvers` on
  the base branch, or ask an approver to run the command

#### Scenario: Denied because a source failed

- **GIVEN** the chain reaches `write` and the permission API errors
- **WHEN** an actor comments `/reeve apply`
- **THEN** the PR comment and the CI log both say the `write` check could not
  be evaluated, with the redacted API error
- **AND** both say to re-run the command once the GitHub API answers

#### Scenario: Ignored comment approval

- **WHEN** a `/reeve approve` comment does not count because its author is
  not authorized for a stack
- **THEN** the CI log records the commenter, the stack, and the deciding
  source
- **AND** the approval section of the PR comment lists it as ignored with the
  same reason

### Requirement: Chain precedence and invocation trust

The effective chain MUST resolve from the `--approval-chain` flag, then the
trusted `approvals.chain` key, then `standard`, and the log MUST name the
source. A flag from an untrusted caller or comment surface MUST NOT replace a
chain set in trusted configuration; that attempt MUST fail closed, naming
`untrusted-invocation-cannot-override-approval-chain`, the configured chain,
and the attempted chain.

#### Scenario: Untrusted flag

- **GIVEN** trusted configuration sets `approvals.chain: codeowners`
- **AND** `--approval-chain=associations` arrives from an untrusted surface
- **WHEN** the run resolves the chain
- **THEN** resolution fails closed before dispatch or approval evaluation,
  naming the rule, `codeowners`, and `associations`

#### Scenario: Trusted flag

- **GIVEN** trusted configuration sets `approvals.chain: codeowners`
- **WHEN** a trusted invocation passes `--approval-chain=standard`
- **THEN** the effective chain is `standard`, and the log says the flag
  supplied it
