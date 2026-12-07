# scaffold-pinned-versions

## Why

`reeve init` wrote `pulumi_version: latest` (or terraform/opentofu) into the
scaffolded workflow caller - and the same `latest` into the manual workflow
printed in next-steps. `latest` installs a moving engine version on the PR
runner: a provider or language behavior change can land unnoticed mid-review,
and the version a PR previewed is not the version the apply runs days later.
The documentation and examples already pin explicit versions in every sample.

## What

The scaffold writes real pinned versions as single-source-of-truth constants
in the scaffold package (used by both the workflow renderer and `init`'s
next-steps text): pulumi `3.279.0`, terraform `1.17.3`, and opentofu
`1.13.11`, the latest stable releases on 2026-12-06. The docs and examples use
the same pins, and a test keeps the docs equal to the constants. The
reeve-test harness still runs pulumi 3.262.0, terraform 1.16.2, and opentofu
1.12.6 until its pins are bumped. Bumping these is a deliberate change,
alongside the docs.

Users choose their own version. The scaffold only writes a starting value
into the generated caller; the `pulumi_version`, `terraform_version`, and
`opentofu_version` inputs still accept any version the setup action accepts,
including `latest`.

## Scope

- `internal/config/scaffold/scaffold.go` (constants + renderer).
- `cmd/reeve/init.go`: the next-steps manual-workflow text is `reeve init`
  output too; it prints the same pinned constants (single source of truth for
  both surfaces).

## Impact

- New users only: newly scaffolded configs pin real versions instead of
  `latest`.
