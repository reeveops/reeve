# PR flow - deltas

## ADDED Requirements

### Requirement: The level is read from the response's permission flags

Every `/reeve` command dispatch and every counted `pr_comment` approval MUST
require the comment actor to hold at least the `required-permission` level.
The level MUST come from the `user.permissions` flags of the
collaborator-permission response, mapped `admin` to admin, `maintain` to
maintain, and `push` to write. Anything less is below the bar. The legacy
top-level `permission` string MUST NOT be used. A denial MUST name the actor, the
association, the observed level, and the required level.

#### Scenario: The level comes from the permission flags

- **GIVEN** the collaborator-permission response carries `maintain: true`
  with `admin: false` for the actor
- **WHEN** an actor whose required level is `write` dispatches a command
- **THEN** the level maps to `maintain` and the command runs
- **AND** the trace names the observed level and the assigned `role_name`

#### Scenario: A custom repository role

- **GIVEN** the collaborator holds a custom repository role whose base role
  is `write`, so the flags carry `push: true` and `maintain: false` while
  `role_name` names the custom role
- **WHEN** an actor whose required level is `write` dispatches a command
- **THEN** the level maps to `write` from the base-role flags and the
  command runs
- **AND** the trace and audit record name the custom `role_name` verbatim -
  a custom role is NEVER refused merely for having a name the mapping does
  not recognize

#### Scenario: A response that cannot be interpreted

- **GIVEN** the collaborator-permission response is missing the
  `user.permissions` object, the `user` is `null`, or the object cannot be
  parsed
- **WHEN** any command is dispatched for that actor
- **THEN** the dispatch refuses, naming exactly what the response carried
  (for example: no permissions object, or a null collaborator) and the
  required level
- **AND** nothing assumes a level from an uninterpretable response

#### Scenario: Org member without repo access

- **GIVEN** the actor's `author_association` is `MEMBER`
- **AND** their mapped level is below `required-permission`
- **WHEN** the actor dispatches `/reeve apply`
- **THEN** the command is refused, naming the actor, the association, the
  observed level, and the required level
- **AND** nothing runs

#### Scenario: The permission lookup fails

- **GIVEN** the collaborator-permission API errors for the actor
- **WHEN** the actor dispatches any `reeve` command
- **THEN** the dispatch refuses as if the permission were below the level
- **AND** the refusal states that the permission could not be evaluated

#### Scenario: An unknown actor

- **GIVEN** the collaborator-permission API reports no relation for the
  actor
- **WHEN** the actor dispatches any `reeve` command
- **THEN** the permission is treated as `none` and the command is refused

#### Scenario: An explicit command input on a comment event is checked too

- **GIVEN** a workflow passes the action's `command:` input on an
  `issue_comment` or `pull_request_review` event
- **AND** the commenter passes the bot guard and `allowed-associations`
- **WHEN** the event is classified
- **THEN** the same permission lookup runs for the commenter before dispatch
- **AND** a refusal fails the step and names the actor, the association, the
  observed level, and the required level, in the same form as a typed
  comment command

#### Scenario: Break-glass uses the same lookup

- **GIVEN** the collaborator-permission API is failing
- **WHEN** an authorized operator comments `/reeve breakglass`
- **THEN** the dispatch refuses, because break-glass is a comment command and
  passes the same gate
- **AND** the refusal states that the permission could not be evaluated and
  that the comment can be re-run once the API answers
- **AND** no break-glass apply starts without a resolved permission level

#### Scenario: Workflow-owned events are unchanged

- **GIVEN** `command:` input supplied by `workflow_dispatch`, `schedule`, or
  `push`
- **WHEN** the event is classified
- **THEN** dispatch proceeds without the comment-actor permission check

### Requirement: allowed-associations remains the prefilter

`allowed-associations` MUST keep its semantics: it filters first, with
unchanged defaults and denial behavior, and a failed association denies
before any permission lookup. A permission failure after a passing
association MUST state that the association passed but the permission did
not.

#### Scenario: Association already denies

- **GIVEN** the actor's association is `NONE` in the default allowlist
- **WHEN** the actor dispatches any `reeve` command
- **THEN** the refusal is the existing association denial, unchanged
- **AND** no permission lookup is made

### Requirement: The permission bar resolves from trusted configuration, with the CLI flag above it

The bar MUST resolve in this order: the `--required-permission` flag, then
the `approvals.required_permission` key from trusted configuration, then the
`required-permission` action input. The config key MUST win over the action
input even when the input is set explicitly. The log MUST name the
effective source. An invalid value at any layer MUST fail closed.

An untrusted flag MUST NOT lower a trusted bar; that fails closed.

#### Scenario: The flag overrides both

- **GIVEN** the config key and the action input are both set (the config key
  to `maintain`, the action input to `write`)
- **WHEN** a trusted invocation starts with `--required-permission=admin`
- **THEN** the effective bar is `admin`, and the log states the flag
  supplied it

#### Scenario: A trusted invocation may lower the configured bar

- **GIVEN** trusted configuration sets the bar to `admin`
- **WHEN** a trusted invocation starts with `--required-permission=write`
- **THEN** the effective bar is `write` under normal flag precedence
- **AND** the log states that the flag supplied it

#### Scenario: An untrusted invocation cannot lower the configured bar

- **GIVEN** trusted configuration sets the bar to `admin`
- **AND** `--required-permission=write` arrives from an untrusted caller or comment surface
- **WHEN** the run resolves the permission bar
- **THEN** resolution fails closed before dispatch or approval evaluation
- **AND** the refusal names `untrusted-invocation-cannot-lower-required-permission`, the configured `admin` bar, and the attempted `write` bar

#### Scenario: An untrusted invocation may maintain or raise the bar

- **GIVEN** trusted configuration sets the bar to `write`
- **WHEN** an untrusted invocation supplies `--required-permission=admin`
- **THEN** the effective bar is `admin`, and the log states the flag supplied it

#### Scenario: The config key overrides an explicitly-set action input

- **GIVEN** the config key is set to `maintain` and the action input is
  explicitly set to `write` on the workflow
- **WHEN** a run starts without the flag
- **THEN** the effective bar is `maintain`, read from TRUSTED configuration,
  and the log states the config key supplied it and that the action input's
  value was overridden

#### Scenario: An invalid value at each layer

- **GIVEN** a value outside the accepted set (`write`, `maintain`, `admin`)
  - on the CLI flag, in the config key, or on the action input
- **WHEN** the run loads the value
- **THEN** the load fails closed, naming the layer the value came from and
  the value itself
- **AND** nothing dispatches or approves with an unknown bar
