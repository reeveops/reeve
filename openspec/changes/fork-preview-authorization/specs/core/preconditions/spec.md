# Preconditions delta

## ADDED Requirements

### Requirement: Fork PR apply is denied in the release candidate

Fork PR apply MUST be denied unconditionally in the release candidate. `apply.allow_fork_prs: true`, `--force`, or break-glass MUST NOT enable it. A denied apply MUST be reported in the PR comment before credentials, locks, policy hooks, or engine execution.

Fork preview credentials are governed separately by the fork preview execution requirement.

#### Scenario: Repository opts in to fork apply

- **GIVEN** `apply.allow_fork_prs: true` in shared configuration
- **WHEN** a fork PR invokes apply in the RC
- **THEN** the fork gate denies apply before credentials, locks, policy hooks, or engine execution
- **AND** the opt-in does not enable fork mutation
- **AND** `reeve lint` warns that `apply.allow_fork_prs` no longer has an effect

#### Scenario: Repository does not opt in

- **WHEN** a fork PR invokes apply without a repository opt-in
- **THEN** the fork gate denies apply and reports the denial in the PR comment

#### Scenario: Force or break-glass cannot bypass the fork gate

- **WHEN** a fork PR invokes apply with `--force` or through break-glass
- **THEN** the fork gate still denies the operation
- **AND** the denial is reported in the PR comment

#### Scenario: Internal PR apply is unaffected

- **WHEN** a non-fork PR invokes apply
- **THEN** this gate does not deny the operation based on fork status
- **AND** the remaining independent apply gates still apply
