# Tasks

- [ ] 1. Add v2 fields to `internal/audit.Entry` and `Stack`; set `SchemaVersion` to `2`.
- [ ] 2. Add `Counted []Approval` to `approvals.Resolution`. Counting does not change.
- [ ] 3. Fill trigger, approvals, gate results, and plan digest in apply, refresh, and force-unlock entries.
- [ ] 4. Add `audit.Reader`: list by day prefix, get, parse v1 and v2, report unreadable keys.
- [ ] 5. Add `audit.Query`: filters, AND/OR rules, newest-first order, injectable clock.
- [ ] 6. Add `reeve audit list` and `reeve audit show` with `table`, `json`, and `jsonl` output and `--allow-partial`.
- [ ] 7. Redact every value on stdout and stderr.
- [ ] 8. Tests: filesystem blob with a read-only store wrapper; each filter; v1 and v2 mix; corrupt entry with and without `--allow-partial`; redaction; golden table output.
- [ ] 9. Docs: `docs/audit.md` with read-only IAM examples; link from `docs/break-glass.md` and `docs/self-hosting.md`.
