# Tasks

## Before implementation

- [ ] 0. Verify the permission-flag mapping on a real repository with a custom repository role: record `user.permissions` and `role_name` for a custom-role holder. If GitHub does not report the base role in the flags, change this spec first.

## Implementation

- [ ] 1. Config key `approvals.chain` (preset name or source list; default `standard`) and CLI flag `--approval-chain`, with load validation naming key, value, and accepted names
- [ ] 2. Presets `standard`, `reeve_config_first`, `codeowners`; sources `codeowners`, `reeve_config`, `write`, `maintain`, `admin`, `associations`
- [ ] 3. Chain evaluator in `internal/core/approvals`: per actor and stack, first source that names anyone decides; all skipped denies; a source that errors denies and stops the walk
- [ ] 4. `codeowners` source reads CODEOWNERS from the latest commit of the default branch; `approvals.chain` and the `reeve_config` approver lists come from the PR's base commit; team expansion through the VCS adapter
- [ ] 5. Permission sources: collaborator-permission lookup mapped from `user.permissions`, cached per login per invocation, failing closed on uninterpretable responses
- [ ] 6. Command dispatch: authorize each target stack; refuse unauthorized stacks with the trace, continue authorized ones; `/reeve help` and `/reeve breakglass` not chain-gated
- [ ] 7. `pr_comment` approval source: a `/reeve approve` counts toward a stack only when its author is authorized for that stack
- [ ] 8. Precedence: flag > trusted config > `standard`; log the effective source; an untrusted flag cannot replace a trusted chain (`untrusted-invocation-cannot-override-approval-chain`)
- [ ] 9. `/reeve explain` shows every source walked and the deciding source; refusals stay one line per stack
- [ ] 9b. Every denial and ignored comment approval writes the same short reason and next step to the CI log (structured, redacted) and the PR comment
- [ ] 10. `reeve lint` warns on entries after a terminal source
- [ ] 11. Tests: table over presets and custom chains x (owner, approver, write, read, org member, unknown); skipped sources; error stops the walk; base-commit config reads and default-branch CODEOWNERS reads ignore HEAD edits; no-stack PR; precedence and untrusted flag; golden output for the explain trace
- [ ] 12. Docs: `approvals.chain` in `docs/configuration.md`, the presets and sources table in `docs/pull-requests.md`, the `[associations]` setting for keeping association-only behavior, and `allowed-associations` as the prefilter
