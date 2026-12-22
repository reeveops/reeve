# config-deprecations - tasks

- [x] 1. Add `RetiredKey`, `RetiredKind` and the table with today's five entries in `internal/config`.
- [x] 2. Add `scanRetired` over a `yaml.Node` tree, with `*` path matching and line numbers.
- [x] 3. Run the scan in `config.Load` before the strict decode. No finding stops the load. Drop `removed` keys from the tree before the decode.
- [x] 4. Record every finding in `Config.DeprecationWarnings` and log each once with `slog.Warn`.
- [x] 5. Load `sinks:` as an alias of `channels:`. Reject a file that sets both.
- [x] 5a. Load the `slack:` block as its one Slack channel, through the function `migrate-config` uses. Reject `slack:` with `channels:`.
- [x] 5b. Add a `migrate-config` rewrite that deletes `apply.command`.
- [x] 6. Delete `removedKeyHint` and the hand-written `slack:` and `sinks:` rejections.
- [x] 7. Add `config.ScanRetiredDir` and print the report from `reeve lint`.
- [x] 8. Add the table test: every entry has `Migrates`, each `Migrates` entry has a working rewrite, each anchor has a docs row.
- [x] 9. Add table-driven loader tests for every entry: loads and warns.
- [x] 10. Add lint tests: all findings are printed and the exit code is 0.
- [x] 11. Add the "Retired keys" section to `docs/configuration.md`. Update `docs/drift.md`, `docs/notifications.md` and `docs/pull-requests.md`.
- [ ] 11a. Update the `slack:` sentence in `openspec/specs/notifications/spec.md` when this change archives.
- [ ] 12. Note the new warnings and the `sinks:`, `slack:` and `apply.command` changes in the release notes.
