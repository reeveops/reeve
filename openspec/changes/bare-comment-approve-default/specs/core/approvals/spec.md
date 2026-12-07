# Approvals - deltas

## ADDED Requirements

### Requirement: Bare comment approvals count by default

A bare `/reeve approve` comment (no SHA) that passes `pr_comment` authorization
MUST count toward the approval gate when `allow_unpinned_comment_approvals` is
unset or `true`, including under `dismiss_on_new_commit`. It MUST stay valid
after new commits, because a comment carries no authoritative commit id.

#### Scenario: Bare approve with the default config

- **GIVEN** `pr_comment` is enabled and `allow_unpinned_comment_approvals` is unset
- **WHEN** an authorized non-author posts `/reeve approve`
- **AND** a new commit is pushed afterwards
- **THEN** the approval counts toward the gate

#### Scenario: A pinned approval on an old commit

- **GIVEN** the default config
- **WHEN** an approver posts `/reeve approve <sha>` and a new commit is then pushed
- **THEN** the approval is dismissed as stale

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
