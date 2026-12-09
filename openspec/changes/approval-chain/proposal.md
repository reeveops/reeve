# approval-chain

## Why

`/reeve` command dispatch and `/reeve approve` comment approvals gate only on
`author_association` (`OWNER`, `MEMBER`, `COLLABORATOR`). `MEMBER` means org
membership, not repository access: an org member with no access to the repo
can run `/reeve apply`, which writes to the operator's cloud account.

A fixed "must have write access" bar fixes that, but it ignores the lists
operators already maintain: CODEOWNERS and the approver lists in
`.reeve/shared.yaml`. Teams want the people named for a path or stack to be
the ones who act on it, with repository permission only as the fallback.

## What

- A new setting, `approvals.chain`, decides who may dispatch `/reeve`
  commands and whose `/reeve approve` comments count. It is an ordered list
  of authorization sources. The first source that names anyone for the
  target stack decides; later sources are not consulted.
- Sources:

  | Source | Names | Decides when |
  | --- | --- | --- |
  | `codeowners` | Owners of the PR's changed files in the stack | A CODEOWNERS rule with owners matches at least one of those files |
  | `reeve_config` | The stack's effective `approvers` (default merged with matching `stacks` rules) | That list is non-empty |
  | `write`, `maintain`, `admin` | Actors with at least that repository permission | Always |
  | `associations` | Actors whose `author_association` is in `allowed-associations` | Always (today's behavior) |

- Presets, so most repos set one word:

  | Preset | Chain |
  | --- | --- |
  | `standard` (default) | `codeowners`, `reeve_config`, `write` |
  | `reeve_config_first` | `reeve_config`, `codeowners`, `write` |
  | `codeowners` | `codeowners`, `write` |

- A custom chain is a YAML list of sources in the order to consult them,
  for example `[reeve_config, codeowners, maintain]`. A custom chain with no
  `write`/`maintain`/`admin`/`associations` entry denies any target that none
  of its list sources covers.
- CLI flag `--approval-chain` (preset name or comma-separated sources)
  mirrors the config key.
- `allowed-associations` stays the dispatch prefilter, unchanged.
- `/reeve breakglass` keeps its own `break_glass.authorized` sources and is
  not gated by the chain.

## Scope

- Command dispatch authorization and the `pr_comment` approval source.
- `pr_review` approval counting is unchanged.
- An org-wide or central configuration source (for example a `.github` or
  central config repository) is out of scope. It is a later change that will
  add a source to this chain.

## Compatibility

Behavior change: under the default `standard` chain, an actor who passes
`allowed-associations` but is not named by CODEOWNERS or the stack's
approvers, and lacks write access, can no longer run `/reeve` commands or
approve by comment. This replaces the documented association-only default.

Operators who want the current behavior set `approvals.chain: [associations]`.

No existing key is renamed or removed.
