# Tasks

- [x] 1. Default `allow_unpinned_comment_approvals` to `true` when unset in `shared.yaml`.
- [x] 2. On a public repository, count a bare approve only when the setting is explicit.
- [x] 3. Keep an explicit `false` (default rule or stack pattern) requiring a full-SHA approval.
- [x] 4. Trace text names the rule setting, or the public-repository requirement, and the command to post.
- [x] 5. Tests: flag values, per-stack lockdown, and a bare approve after a new commit through config, `Resolve` and `Evaluate` on private and public repositories.
- [x] 6. Update `docs/pull-requests.md` and `docs/configuration.md`.
- [x] 7. Mark the commit as a breaking change so the release notes call out the looser default.
