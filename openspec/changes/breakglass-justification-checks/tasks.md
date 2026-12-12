# breakglass-justification-checks - tasks

- [x] 1. `breakglass.JustificationPolicy`, `CheckJustification`, `JustificationError`, `DefaultMinLength`, `DefaultBanned`.
- [x] 2. `break_glass.justification.min_length` and `banned` (`default` or a list) in `schemas.BreakGlassYAML`.
- [x] 3. Load-time validation: negative `min_length`; banned phrase empty after normalization; unknown `banned` scalar.
- [x] 4. `--justification-min-length` and `--justification-banned` on `reeve run apply`, overriding config when passed.
- [x] 5. `run.Apply` checks before `GetPR`; logs a structured, redacted line and posts the refusal comment.
- [x] 6. `render.BreakGlassRefused` with golden files for empty, min length and banned refusals.
- [x] 7. Table-driven tests: core check, config load and validation, run refusal (no lock, no engine call, comment posted).
- [x] 8. Update `docs/break-glass.md` and `docs/configuration.md`.
- [x] 9. Call out the new 10-character default in the PR description and release notes.
