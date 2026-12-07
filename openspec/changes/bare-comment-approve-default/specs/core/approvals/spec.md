# Approvals - deltas

## ADDED Requirements

### Requirement: Bare comment approvals count by default on private repositories

On a private repository, a bare `/reeve approve` comment (no SHA) that passes
`pr_comment` authorization MUST count toward the approval gate when
`allow_unpinned_comment_approvals` is unset or `true`, including under
`dismiss_on_new_commit`. It MUST stay valid after new commits, because a comment
carries no authoritative commit id.

#### Scenario: Bare approve with the default config on a private repository

- **GIVEN** a private repository, `pr_comment` enabled, and `allow_unpinned_comment_approvals` unset
- **WHEN** an authorized non-author posts `/reeve approve`
- **AND** a new commit is pushed afterwards
- **THEN** the approval counts toward the gate

#### Scenario: A pinned approval on an old commit

- **GIVEN** the default config
- **WHEN** an approver posts `/reeve approve <sha>` and a new commit is then pushed
- **THEN** the approval is dismissed as stale

### Requirement: Public repositories require an explicit opt-in for bare approvals

On a public repository under `dismiss_on_new_commit`, a bare comment approval
MUST count only when the resolved rule sets `allow_unpinned_comment_approvals:
true` explicitly. Otherwise the trace MUST say so and name the full-SHA command
to post.

#### Scenario: Bare approve on a public repository with the default config

- **GIVEN** a public repository and `allow_unpinned_comment_approvals` unset
- **WHEN** an authorized, listed non-author posts `/reeve approve`
- **THEN** the approval does not count
- **AND** the trace names `allow_unpinned_comment_approvals: true` and the `/reeve approve <head>` command

#### Scenario: Public repository opts in

- **GIVEN** a public repository and `allow_unpinned_comment_approvals: true`
- **WHEN** an authorized, listed non-author posts `/reeve approve` and a new commit is then pushed
- **THEN** the approval counts toward the gate

### Requirement: Stacks can require SHA-pinned comment approvals

When `allow_unpinned_comment_approvals` is `false` for the resolved stack and
`dismiss_on_new_commit` is on, a bare comment approval MUST NOT count. The trace
MUST name the setting and the full-SHA command to post.

#### Scenario: A stack locks comment approvals to a SHA

- **GIVEN** stack pattern `*/prod` sets `allow_unpinned_comment_approvals: false`
- **WHEN** an authorized non-author posts `/reeve approve` on a PR changing `api/prod`
- **THEN** the approval does not count for `api/prod`
- **AND** the trace names `allow_unpinned_comment_approvals: false` and the
  `/reeve approve <head>` command
- **AND** the same comment still counts for a stack the pattern does not match
