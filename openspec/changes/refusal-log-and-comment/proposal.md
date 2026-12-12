# Every refusal reaches the CI log and the PR comment

## Why

reeve fails closed, but it did not always say why in both places people
look. A gate-blocked apply was logged only at Debug, so a normal CI log did
not say why the apply was held back. A state-auth failure set the PR
comment's error and wrote no log line. Errors that stopped a command before
its normal comment (config, VCS, PR head moved, preview history) went only to
stderr, unredacted, and never to the PR.

## What changes

- Every blocked or failed stack in apply, refresh and preview writes one
  structured log line (`op`, `stack`, `pr`, `actor`, `source`, `reason`,
  `next`) and one PR comment line with the same reason and next step. Gate
  blocks log at Info; failures log at Error.
- The apply, preview and refresh comments show a `**Next:**` line under a
  blocked or failed stack. Each gate has one next step
  (`preconditions.NextStep`).
- A run-level apply refusal writes a log line and an entry on the apply
  timeline comment.
- PR-triggered commands (`run preview`, `run apply`, `run refresh`,
  `run ready`, `run approved`, `run explain`, `run pr-help`) report a failure
  that stops them before their normal comment: a log line and one
  per-command comment (`<!-- reeve:failure:<op> -->`), edited on retry.
- The final `Error:` line on stderr goes through the redactor.

## Scope

Logging and comment text only. No gate, exit code, or config changes.
`reeve locks` and `reeve drift` are operator or scheduled commands with no PR
to comment on; their failures stay in the CI log.
