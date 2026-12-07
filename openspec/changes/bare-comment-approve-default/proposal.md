# Bare comment approvals count by default

## Why

Reeve's approach is the easiest sane path first, with lockdown available when a
team needs it. Since v0.6.0, a bare `/reeve approve` has been dismissed under the
default `dismiss_on_new_commit: true`, so every comment approver must paste a
40-character SHA unless the operator found and set
`allow_unpinned_comment_approvals: true`. Most teams want a bare approve to
work.

## What changes

- `allow_unpinned_comment_approvals` defaults to `true`. A bare
  `/reeve approve` from an authorized commenter counts and stays valid after new
  commits.
- Setting it to `false`, globally or per stack pattern, restores the
  current behavior: only `/reeve approve <full-sha>` counts, and it is dismissed
  once HEAD moves.
- Unchanged: PR reviews and SHA-pinned comment approvals still follow
  `dismiss_on_new_commit`. A short SHA never counts. The authorization checks
  (prefix, author association, not a bot, not the PR author) are unchanged.

## Impact

- **Security default loosens.** Repositories that relied on the default now
  accept bare approvals that survive later pushes. Operators who want the
  previous behavior set `allow_unpinned_comment_approvals: false`. Release notes
  must say so.
- Code: `internal/run/config_extract.go` (default), trace wording in
  `internal/core/approvals/rules.go`, comments in `internal/config/schemas` and
  `internal/vcs/github`.
- Docs: `docs/pull-requests.md`, `docs/configuration.md`.
