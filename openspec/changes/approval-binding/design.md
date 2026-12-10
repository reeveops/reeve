# Design: approval binding

## Context

A plain `/reeve approve` comment carries no commit ID, and git committer
timestamps are set by whoever pushes. reeve cannot tell which commit a plain
approve reviewed. Before this change, `allow_unpinned_comment_approvals`
(default `false`) refused every plain approve under `dismiss_on_new_commit`.
Any new commit, a base-branch merge included, dismissed a pinned approval.

## Decisions

### Three modes in one setting

`approval_binding` takes `standard`, `sha` or `strict_sha` on any approval
rule. Stack rules override the default rule. A true/false setting could not
express the middle mode.

| Mode | Plain approve | Pinned approval after a base merge |
| --- | --- | --- |
| `standard` | Counts | Kept |
| `sha` | Does not count | Kept |
| `strict_sha` | Does not count | Dismissed |

### Default

Unset resolves to `standard`, so the easy path works without config. A fork PR
resolves to `sha`: the fork author can push new code after a plain approve.
Repository visibility does not pick the default.

### Carry-over across base merges

Under `standard` and `sha`, a pinned approval on an earlier commit counts when
that commit and HEAD have the same PR changes. `internal/vcs/github` builds a
fingerprint from GitHub's compare API (`base...sha`): the sorted status, path,
previous path and blob SHA of every changed file. `internal/run` fills
`approvals.PR.SameChanges` through the optional `prChangeFingerprinter`
interface. Core stays pure: it reads the map and never calls the VCS.

The gate fails closed. An API error, or a comparison of 300 files or more,
proves nothing and leaves the commit out of the map, so the approval is
dismissed.

### Short SHAs

A comment approval naming anything but the full 40-character HEAD SHA never
counts, in every mode. A short prefix can be ground and planted before the
commit it names exists.

### Retired key stays loadable

`allow_unpinned_comment_approvals` still loads: `true` resolves to `standard`
and `false` to `strict_sha`, which matches its old behavior. A rule that sets
both keys fails validation with `config.ErrApprovalBindingConflict`.
`reeve migrate-config` rewrites the old key. Existing configs load unchanged.

### CLI flag

`--approval-binding` overrides `approvals.default.approval_binding` on
preview, apply, refresh, approved, ready, explain and `rules explain`. A stack
rule that sets its own value still wins. An invalid value fails with
`config.ErrUnknownApprovalBinding`. `reeve rules explain` prints the resolved
binding.

### Showing the SHA

With comment approvals enabled, each preview comment shows
`/reeve approve <full-sha>` for the planned commit in a code block, so
GitHub's copy button pastes it.

## Risks

- Under `standard`, every push after a plain approve still counts as approved.
  Teams that need more set `sha` or `strict_sha`. The docs say this where the
  modes are described.
- A merge that touches a file the PR changes dismisses pinned approvals under
  `sha`. That is intended: the reviewed changes no longer match.
