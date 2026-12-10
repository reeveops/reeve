# Approval binding: standard, sha and strict_sha

## Why

Since v0.6.0, reeve dismisses a plain `/reeve approve` under the default
`dismiss_on_new_commit: true`. Every comment approver must paste the
40-character SHA, and any new commit dismisses every approval, including a
merge of the base branch that leaves the PR's changes untouched. Combined with
`require_up_to_date`, each sync with master forces a new round of approvals.
Approvers also have no easy place to copy the full SHA from: reeve's comments
show only a 7-character SHA, which never counts.

## What changes

- `approval_binding` replaces `allow_unpinned_comment_approvals` on every
  approval rule. It has three values:

  | Value | Plain `/reeve approve` | Approval after a base merge |
  | --- | --- | --- |
  | `standard` | Counts | Kept |
  | `sha` | Does not count | Kept |
  | `strict_sha` | Does not count | Dismissed |

- Unset is `standard` on every repository, except on a fork PR, where it is
  `sha`: the fork author can push after a plain approval. Teams lock down with
  `sha` or `strict_sha`.
- Under `standard` and `sha`, a pinned approval (PR review or
  `/reeve approve <full-sha>`) on an earlier commit still counts when that
  commit and HEAD change the same files to the same contents relative to the
  base branch. reeve proves this from GitHub's compare API (path, status,
  previous path and blob SHA of every changed file). An API error or a
  comparison of 300 files or more cannot prove the match, so the approval is
  dismissed.
- When comment approvals are enabled, each preview comment shows
  `/reeve approve <full-sha>` for the planned commit in a code block, so
  GitHub's copy button pastes it. It counts under every binding.
- `reeve migrate-config` rewrites the old key: `true` becomes `standard` and
  `false` becomes `strict_sha`, which matches what `false` did. The loader
  still accepts the old key with the same mapping, and rejects a rule that
  sets both keys.
- Unchanged: a short SHA never counts. The `pr_comment` authorization checks
  are unchanged. With `dismiss_on_new_commit: false`, every approval counts.

## Impact

- **Breaking: the default loosens on private repositories.** After a plain
  approve, every later push to the PR still counts as approved. Operators who
  want the previous behavior set `approval_binding: strict_sha`. The commit
  carries a `BREAKING CHANGE:` footer so release notes include it.
- **Config key rename, not breaking.** `allow_unpinned_comment_approvals` still
  loads as an alias. `reeve migrate-config` rewrites it.
- Code: `internal/core/approvals` (binding, carry-over), `internal/run`
  (gate inputs, preview comment), `internal/vcs/github` (change fingerprint),
  `internal/config` (schema, validation, migration), `internal/core/render`.
- Docs: `docs/pull-requests.md`, `docs/configuration.md`.

## Not in this change

Pinning a plain approve to the HEAD that reeve reads when it handles the
`issue_comment` event would let `standard` dismiss plain approvals on new
commits without asking for a SHA. It needs a place to store the SHA and a
decision on a push that lands just before the comment, so it is left for a
separate proposal.
