# Tasks

## Design gate

- [x] Define the command and one-shot record model: no receipt for validation-only or prerequisite-blocked runs; claim immediately before the first authorized side effect after worker/binding checks.
- [x] Define early trust classification and fail-closed behavior.
- [x] Define approved-fork credential selection.
- [x] Define the worker-isolation prerequisite.
- [x] Resolve the RC default: credentialed fork engine execution ships DISABLED - every fork preview is validation-only until a working isolated worker and validated approved-fork bindings exist; no key, flag, force, or break-glass path enables it. Recorded in proposal.md and design.md with its delta in specs/core/pr-flow.
- [ ] Approve the OpenSpec design.

## Implementation

- [ ] Add strict command parsing and action dispatch.
- [ ] Add immutable authorization and consumption records.
- [ ] Key the write-once consumption receipt by authorization identity; create it only after worker/binding prerequisites pass and immediately before source-fetch credential acquisition; test concurrent claims under the race detector.
- [ ] Test that validation-only and prerequisite-blocked runs create no receipt, leave authorization unconsumed, and still write terminal intent/outcome audit records.
- [ ] Resolve PR metadata before every preview side effect.
- [ ] Fetch, detach, and verify the authorized HEAD in the isolated worker before credential acquisition.
- [ ] Add the approved-fork auth match dimension and fail-closed read-only proof validation.
- [ ] Deny fork apply and refresh without override paths, including repositories with the former fork-apply opt-in.
- [ ] Add intent, consumption, and terminal audit records.
- [ ] Add malicious fork, stale and mismatched SHA, replay, metadata failure, and audit failure tests.
- [ ] Test unavailable worker isolation, invalid read-only proof, and secret-free validation.
- [ ] Test that a missing approved-fork binding resolves no provider and performs no credentialed source fetch.
- [ ] Test that force and break-glass cannot authorize fork apply or refresh.
- [ ] Add user documentation for runner isolation and read-only IAM.
- [ ] Update `docs/configuration.md` and the `AllowForkPRs` schema comment: `apply.allow_fork_prs` no longer enables fork apply.
- [ ] Make `reeve lint` warn when `apply.allow_fork_prs` is true.
- [ ] When archiving, replace the `## Fork PR gate` prose in `openspec/specs/core/preconditions/spec.md` with the added requirement.
- [ ] Run `mise run check`, which includes race tests, `govulncheck`, and `gosec`.
- [ ] Run strict OpenSpec validation.
