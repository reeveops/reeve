# Approvals - deltas

## ADDED Requirements

### Requirement: Approval binding sets how approvals tie to commits

Each approval rule MAY set `approval_binding` to `standard`, `sha` or
`strict_sha`. Any other value MUST fail config validation. Unset MUST resolve
to `sha` on a fork PR and to `standard` on every other PR. The binding MUST
only apply while `dismiss_on_new_commit` is on.

#### Scenario: Unset binding counts a plain approve

- **GIVEN** a private or public repository, a PR from a branch in that repository, and no `approval_binding`
- **WHEN** an authorized, listed non-author posts a plain `/reeve approve`
- **THEN** the approval counts

#### Scenario: Unset binding on a fork PR

- **GIVEN** a PR from a fork and no `approval_binding`
- **WHEN** an authorized, listed non-author posts a plain `/reeve approve`
- **THEN** the approval does not count
- **AND** the trace says fork PRs default to `approval_binding: sha` and names the `/reeve approve <head>` command

#### Scenario: A stack tightens the binding

- **GIVEN** `approvals.default.approval_binding: sha` and stack pattern `*/prod` setting `strict_sha`
- **WHEN** rules resolve for `api/dev` and `api/prod`
- **THEN** `api/dev` uses `sha` and `api/prod` uses `strict_sha`

### Requirement: Plain comment approvals count only under standard

A plain `/reeve approve` comment (no SHA) that passes `pr_comment`
authorization MUST count under `standard`, including after new commits,
because a comment carries no authoritative commit id. It MUST NOT count under
`sha` or `strict_sha`, and the trace MUST name the binding and the full-SHA
command to post.

#### Scenario: Plain approve on a private repository with the default config

- **GIVEN** a private repository and no `approval_binding`
- **WHEN** an authorized non-author posts `/reeve approve`
- **AND** a new commit is pushed afterwards
- **THEN** the approval counts toward the gate

#### Scenario: Plain approve under sha

- **GIVEN** `approval_binding: sha`
- **WHEN** an authorized non-author posts `/reeve approve`
- **THEN** the approval does not count
- **AND** the trace names `approval_binding: sha` and the `/reeve approve <head>` command

### Requirement: Approvals survive base merges except under strict_sha

Under `standard` and `sha`, a pinned approval on an earlier commit MUST count
when that commit and HEAD change the same paths, with the same status,
previous path and blob, relative to the base branch. Reeve MUST dismiss it
when the match cannot be proven: a different change, a VCS error, or a
comparison at the API's file limit. Under `strict_sha`, a pinned approval MUST
count only on HEAD.

#### Scenario: Master merged into the PR

- **GIVEN** a PR review on commit A, and HEAD is A with master merged in, touching no file the PR changes
- **WHEN** the approval gate evaluates under `sha`
- **THEN** the approval counts
- **AND** the trace says it was kept because only the base branch moved

#### Scenario: The merge changes a PR file

- **GIVEN** a PR review on commit A, and HEAD merges a master change to a file the PR also changes
- **WHEN** the approval gate evaluates under `standard`
- **THEN** the approval is dismissed

#### Scenario: Master merged under strict_sha

- **GIVEN** `approval_binding: strict_sha`, a review on commit A, and HEAD is A with master merged in
- **WHEN** the approval gate evaluates
- **THEN** the approval is dismissed and the trace says `strict_sha` requires approval of HEAD

#### Scenario: The comparison cannot be completed

- **GIVEN** a review on an earlier commit and a compare API error or a comparison of 300 files or more
- **WHEN** the approval gate evaluates under `standard`
- **THEN** the approval is dismissed

### Requirement: Preview comments give the approve command for the planned commit

When the `pr_comment` source is enabled, each preview comment MUST show the
configured approve command followed by the full SHA of the commit it planned,
in its own code block.

#### Scenario: Comment approvals enabled

- **GIVEN** `pr_comment` is enabled with the default command
- **WHEN** reeve posts a preview for commit `<sha>`
- **THEN** the comment shows the full `<sha>` and the command `/reeve approve <sha>`

### Requirement: The retired unpinned-approval key still loads

A rule that sets `allow_unpinned_comment_approvals` and not `approval_binding`
MUST load. `true` MUST resolve to `standard` and `false` to `strict_sha`. A
rule that sets both keys MUST fail config validation, naming both keys.

#### Scenario: An existing config upgrades without edits

- **GIVEN** `approvals.default.allow_unpinned_comment_approvals: false` and no `approval_binding`
- **WHEN** reeve loads the config
- **THEN** the config loads
- **AND** the default rule's binding is `strict_sha`

#### Scenario: Both keys on one rule

- **GIVEN** a rule that sets `approval_binding: sha` and `allow_unpinned_comment_approvals: true`
- **WHEN** reeve validates the config
- **THEN** validation fails with an error naming both keys

### Requirement: Short-SHA comment approvals follow the binding

While `dismiss_on_new_commit` is on, a comment approval that names a value that
is not 40 characters MUST count as a plain approve under `standard`. Under
`sha` and `strict_sha` it MUST be refused, with a trace that names the
full-SHA command to post.

#### Scenario: Short SHA under the default binding

- **GIVEN** a PR from a branch in the repository and no `approval_binding`
- **WHEN** an authorized, listed non-author posts `/reeve approve abc1234`
- **THEN** the approval counts as a plain approve
- **AND** the trace says it was treated as a plain approve

#### Scenario: Short SHA under sha

- **GIVEN** `approval_binding: sha`
- **WHEN** an authorized, listed non-author posts `/reeve approve abc1234`
- **THEN** the approval does not count
- **AND** the trace names the full-SHA command to post

### Requirement: Edited comment approvals count only when self-edited

An edited approve comment MUST count only when GitHub's edit history shows the
commenter made every edit. A comment edited by anyone else, by an unknown
editor, or whose history cannot be read MUST be refused, with a trace that
names the command to post again.

#### Scenario: Commenter fixes their own comment

- **GIVEN** a `/reeve approve` comment that its author edited
- **WHEN** reeve evaluates approvals
- **THEN** the approval counts

#### Scenario: PR author edits a reviewer's comment

- **GIVEN** a reviewer's comment that the PR author edited into `/reeve approve`
- **WHEN** reeve evaluates approvals
- **THEN** the approval does not count
- **AND** the trace says the comment was edited after posting and names the command to post
