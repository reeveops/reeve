# Preconditions - deltas

## MODIFIED Requirements

### Requirement: Required-checks gate

A commit with no check runs AND no combined statuses MUST NOT pass the
required-checks gate: zero observed checks is not passing evidence. The
denial MUST name the SHA, the rule, and the opt-out key
(`preconditions.allow_zero_checks`). The gate MAY treat zero evidence as
passing only when the operator opts out via that key or the matching CLI
flag - repositories where reeve is the only check. Legacy combined statuses
count as check evidence; zero check runs with statuses present follows the
normal status path. The failing-check detail MUST surface in the gate reason
on the PR comment, and check names/status contexts MUST pass through the
run-layer redactor before reaching gate traces, logs, or comments.

#### Scenario: No checks ran at all

- **GIVEN** `require_checks_passing: true` and a commit with zero check runs
  and zero statuses
- **WHEN** the required-checks gate evaluates
- **THEN** the apply is denied
- **AND** the refusal reads: "Required checks: no check runs found on
  `<sha>`. Zero checks is not treated as passing. Wait for CI, or set
  `preconditions.allow_zero_checks` if this repo has no other checks."

#### Scenario: A repo whose only check is reeve

- **GIVEN** the same commit evidence and
  `preconditions.allow_zero_checks: true`
- **WHEN** the required-checks gate evaluates
- **THEN** the gate passes for lack of other checks

### Requirement: The PR head cannot opt itself out of the zero-checks denial

The PR head can edit `preconditions.allow_zero_checks`.
Reeve MUST use the config value only when the PR changes no `.reeve/*.yaml` or `.reeve/*.yml` file.
When the PR changes one, the value MUST be ignored and logged, and the refusal MUST name the ignored key and the changed files.
GitHub lists at most 3000 PR files. When the list reaches that limit, reeve MUST ignore the value and say why, because a config change can be past the limit.
The `--allow-zero-checks` flag comes from the workflow and MUST apply on every PR.

#### Scenario: A PR sets allow_zero_checks in its own config

- **GIVEN** `require_checks_passing: true`, a commit with zero checks, and a PR that sets `preconditions.allow_zero_checks: true` in `.reeve/shared.yaml`
- **WHEN** the required-checks gate evaluates
- **THEN** the apply is denied
- **AND** the refusal starts with `preconditions.allow_zero_checks was not used because this PR changes .reeve/shared.yaml`

#### Scenario: The flag on a PR that changes config

- **GIVEN** a commit with zero checks, a PR that changes `.reeve/shared.yaml`, and `--allow-zero-checks` in the workflow
- **WHEN** the required-checks gate evaluates
- **THEN** the gate passes

#### Scenario: A PR at the file-list limit

- **GIVEN** `preconditions.allow_zero_checks: true`, a commit with zero checks, and a PR whose file list has 3000 entries
- **WHEN** the required-checks gate evaluates
- **THEN** the apply is denied
- **AND** the refusal says the PR lists 3000 or more files
