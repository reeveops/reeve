# Tasks

- [x] 1. Add `preconditions.NextStep` with one next step per gate.
- [x] 2. Add `StackSummary.Next` and `StackSummary.Source`; render `**Next:**` in apply, preview and refresh comments.
- [x] 3. Route every blocked or failed stack in apply, refresh and preview through `reportStack` (log + summary).
- [x] 4. Report run-level apply refusals from a deferred handler: log line + timeline entry.
- [x] 5. Add `failureReporter` to `run preview`, `run apply`, `run refresh`, `run ready`, `run approved`, `run explain` and `run pr-help`.
- [x] 6. Redact the final `Error:` line in `main`.
- [x] 7. Tests: gate block, state-auth failure and PR-head refusal through `Apply`; every failure source through `reportStack`; command reporter; redacted error line; golden comments.
