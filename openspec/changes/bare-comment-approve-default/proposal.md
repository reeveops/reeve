# Bare comment approvals count by default on private repositories

## Why

Since v0.6.0, reeve dismisses a bare `/reeve approve` under the default
`dismiss_on_new_commit: true`. Every comment approver must paste the
40-character SHA unless the operator sets
`allow_unpinned_comment_approvals: true`. This change counts a bare approve by
default on private repositories and keeps the SHA requirement as an opt-in.

## What changes

- An unset `allow_unpinned_comment_approvals` counts a bare `/reeve approve`
  from an authorized commenter on a private repository. The approval stays
  valid after new commits.
- On a public repository an unset value keeps the v0.6.0 behavior: a bare
  approve counts only when the operator sets
  `allow_unpinned_comment_approvals: true` explicitly. An outside contributor
  can push to the head branch of a public-repository PR, so the default stays
  strict there, as `allow_unlisted_approvals_on_public` does.
- Setting it to `false`, globally or per stack pattern, requires
  `/reeve approve <full-sha>` everywhere. That approval is dismissed once HEAD
  moves.
- Unchanged: PR reviews and SHA-pinned comment approvals follow
  `dismiss_on_new_commit`. A short SHA never counts. The `pr_comment`
  authorization checks (prefix, author association, not a bot, not the PR
  author) are unchanged.

## Impact

- **Breaking: the security default loosens on private repositories.** After a
  bare approve, every later push to the PR still counts as approved. Operators
  who want the previous behavior set `allow_unpinned_comment_approvals: false`.
  The commit carries a `BREAKING CHANGE:` footer so release notes include it.
- Code: `internal/run/config_extract.go` (default),
  `internal/core/approvals/rules.go` (public-repository check and trace text),
  comments in `internal/config/schemas` and `internal/vcs/github`.
- Docs: `docs/pull-requests.md`, `docs/configuration.md`.

## Not in this change

Pinning a bare approve to the HEAD that reeve reads when it handles the
`issue_comment` event would close the approve-then-push gap without a SHA. It
needs a place to store the SHA and a decision on the race with a push that
lands just before the comment, so it is left for a separate proposal.
