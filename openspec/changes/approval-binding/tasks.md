# Tasks

- [x] 1. Replace `allow_unpinned_comment_approvals` with `approval_binding` (`standard`, `sha`, `strict_sha`) on every approval rule, with load-time validation.
- [x] 2. Default unset to `standard`, and to `sha` on fork PRs.
- [x] 3. Fingerprint each commit's PR changes from GitHub's compare API; return no fingerprint at 300 files or more.
- [x] 4. Keep pinned approvals on older commits whose fingerprint matches HEAD under `standard` and `sha`; dismiss on any error or mismatch.
- [x] 5. Trace text names the binding and the command to post.
- [x] 6. Show `/reeve approve <full-sha>` for the planned commit in a code block in preview comments.
- [x] 7. `reeve migrate-config` rewrites the old key; the loader still accepts it as an alias.
- [x] 8. Tests: binding matrix, per-stack resolution, plain approve through config/Resolve/Evaluate, fingerprint, gate-input carry-over, migration, validation, golden comments.
- [x] 9. Update `docs/pull-requests.md` and `docs/configuration.md`.
- [x] 10. Mark the commit as a breaking change so the release notes call out the looser default and the rename.
- [x] 11. Add `--approval-binding` to every command that evaluates or explains approvals, and print the resolved binding in `reeve rules explain`.
- [x] 12. Return `config.ErrUnknownApprovalBinding` and `config.ErrApprovalBindingConflict`; tests assert on them.
- [x] 13. Write design.md.
- [x] 14. Under `standard`, count short-SHA comment approvals as plain approves. Refuse them under `sha` and `strict_sha`.
- [x] 15. Count an edited approve comment only when GitHub's edit history shows the commenter made every edit.
