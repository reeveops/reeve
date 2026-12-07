# Fork preview authorization

## Why

Preview executes PR-controlled IaC and resolves normal preview credentials without considering whether the PR comes from a fork.
An `issue_comment` workflow runs with base-repository privileges, so a trusted commenter can accidentally expose those credentials by asking Reeve to run a fork.

## What

- Deny engine execution and credential acquisition for unapproved forks.
- Add a trusted-comment command that authorizes one exact fork HEAD SHA.
- Add fork-specific preview credential bindings.
- Persist authorization intent before any authorized side effect. Create the deterministic one-shot consumption receipt only immediately before the first authorized side effect, after worker and approved-fork binding prerequisites pass and before credentials or engine execution.
- Keep fork apply and refresh denied without an override path, including for repositories that set `apply.allow_fork_prs: true`.
- Ship credentialed fork preview disabled. See [RC default](#rc-default).

## Scope

This change defines fork classification, authorization, audit, and credential selection.
Trusted configuration loading and OS-level worker isolation remain separate prerequisites for enabling credentialed fork execution.

## Compatibility

Internal PR previews and local previews keep their current behavior.

**Breaking:** `apply.allow_fork_prs` (in `shared.yaml`, documented in `docs/configuration.md`) stops enabling fork apply. Repositories that set it to `true` lose fork apply. The key stays accepted so configs still load, and `reeve lint` warns that it has no effect. `reeve migrate-config` does not remove it, because removing it silently would hide the change. The docs and the schema comment change with the implementation, not with this spec.

## RC default

**Credentialed fork execution ships disabled: every fork preview is validation-only.** Even a fully authorized fork runs no engine and acquires no credentials in the RC. Authorization intent and the validation-only outcome are still audited, but a run that executes nothing does not create a consumption receipt and does not consume the authorization.

- The authorization command, records, and audit machinery are specified now so enablement is a deliberate later change, not an accident of a missing gate.
- No configuration key, CLI flag, `--force`, or break-glass path enables fork engine execution or fork apply.
- The action MAY render fork preview results from engine-independent validation only, and states clearly on the PR that engine execution was not run and why.

## Enablement path

Execution stays off until a follow-up change, `fork-preview-execution`, lands. That change:

1. Requires `trusted-config-source` to have shipped, so `trust: approved_fork` bindings are read from the base revision.
2. Adds the `trust: approved_fork` binding key and its read-only proof validation to the auth schema.
3. Names the isolated worker that runs fork code and the test that proves it.
4. Removes the validation-only rule in this spec.

No release is committed for it yet. Until it lands, every fork preview is validation-only.
