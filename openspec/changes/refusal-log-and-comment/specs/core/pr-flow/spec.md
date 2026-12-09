# PR flow - deltas

## ADDED Requirements

### Requirement: Every refusal reaches the CI log and the PR comment

When reeve blocks, refuses, or fails a PR command or one of its stacks, it
MUST write the same short reason and one next step to both the CI log and
the PR comment. Both sinks MUST go through `internal/core/redact`. A refusal
MUST NOT be posted twice.

#### Scenario: Config error before the command's comment

- **GIVEN** a `.reeve/` config that fails to load
- **WHEN** a PR-triggered command runs
- **THEN** the CI log has an Error line with `source=setup` or `source=config`
- **AND** the PR has one `reeve <op> failed` comment with the same reason and next step, edited in place on retry

#### Scenario: Secret in an error

- **GIVEN** an error message that contains a credential
- **WHEN** it is reported
- **THEN** neither the CI log line, the final `Error:` line, nor the PR comment contains the credential

### Requirement: Refusal log lines are structured

A refusal log line MUST carry `op`, `pr`, `source`, `reason` and `next`, plus
`stack` for a per-stack result and `actor` when known. A gate block MUST log
at Info, a refusal that stops the run at Warn, and a failure at Error.

#### Scenario: Gate blocks an apply

- **GIVEN** a stack whose approvals gate fails
- **WHEN** `/reeve apply` runs
- **THEN** the CI log has an Info line with `source=approvals`, the gate reason, and the next step
- **AND** the apply comment shows the reason and a `**Next:**` line with the same next step

#### Scenario: State credentials cannot be acquired

- **GIVEN** a state auth provider that cannot be acquired
- **WHEN** `/reeve apply` reaches the stack
- **THEN** the CI log has an Error line with `source=state_auth` and the redacted reason
- **AND** the apply comment shows the same reason and next step

#### Scenario: PR head moves during apply

- **GIVEN** the PR head moves after checkout
- **WHEN** apply revalidates the head
- **THEN** the run stops with no lock, credential, or engine call
- **AND** the CI log and the apply timeline comment both say the head moved and to wait for the new preview
