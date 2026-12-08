# Tasks

- [x] 1. Replace `allow_unpinned_comment_approvals` with `approval_binding` (`standard`, `sha`, `strict_sha`) on every approval rule, with load-time validation.
- [x] 2. Default unset to `standard` on private repositories and `sha` on public ones.
- [x] 3. Fingerprint each commit's PR changes from GitHub's compare API; return no fingerprint at 300 files or more.
- [x] 4. Keep pinned approvals on older commits whose fingerprint matches HEAD under `standard` and `sha`; dismiss on any error or mismatch.
- [x] 5. Trace text names the binding, or the public-repository default, and the command to post.
- [x] 6. Show `/reeve approve <full-sha>` for the planned commit in a code block in preview comments.
- [x] 7. `reeve migrate-config` rewrites the old key; the loader rejects it with a pointer.
- [x] 8. Tests: binding matrix, per-stack resolution, plain approve through config/Resolve/Evaluate, fingerprint, gate-input carry-over, migration, validation, golden comments.
- [x] 9. Update `docs/pull-requests.md` and `docs/configuration.md`.
- [x] 10. Mark the commit as a breaking change so the release notes call out the looser default and the rename.
