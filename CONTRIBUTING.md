# Contributing to reeve

## License

MIT. By contributing you agree your changes ship under MIT. We will never
relicense reeve. See `LICENSE`.

## Development workflow: OpenSpec

reeve is developed using [OpenSpec](https://openspec.dev/). Per-capability
behavior lives in [`openspec/specs/`](openspec/specs/).

### Small fixes

Typos, obvious bugs, minor refactors: PR directly with tests.

### Non-trivial changes

Every feature or behavior change goes through a proposal in
`openspec/changes/<name>/`:

```
openspec/changes/<name>/
├── proposal.md       # why, what, scope
├── design.md         # technical approach
├── tasks.md          # implementation checklist
└── specs/
    └── <capability>/spec.md   # ADDED / MODIFIED / REMOVED deltas
```

On merge, the proposal archives to
`openspec/changes/archive/YYYY-MM-DD-<name>/` and its delta specs fold
into `openspec/specs/`.

## Principles

1. **No control plane.** No server, no SaaS, and no phone-home analytics. Optional telemetry goes only to user-configured destinations.
2. **Pure core, effectful edges.** `internal/core/*` imports only stdlib
   and sibling core packages. Enforced by `depguard` in `.golangci.yml`.
3. **Small interfaces at use-sites.** No giant central interface.
4. **Engine-agnostic core.** Capability detection only; never branch on
   `Engine.Name()`.
5. **Explicit over clever.** When a rule fires, the user can ask "why?"
   and get a clear trace.
6. **CLI / config parity.** Every runtime behavior has both a flag and a
   setting.
7. **Local-first testing.** Filesystem blob + injectable clock + fake VCS
   client - every CI behavior reproducible on a laptop in seconds.

## Code

- Go toolchain matching the `go` directive in `go.mod` - `mise install` handles it.
- `mise run check` green (fmt + vet + lint + vuln + sec + test).
- Golden-file tests for anything rendered (PR comments, drift reports,
  Slack blocks).
- AI-generated code is welcome per OpenSpec convention; note the agent
  and model in the PR description.

## Docs

- Start with the task and expected result, then link optional detail.
- Use short connected paragraphs, ordered steps, and tables where they help.
- Keep defaults, limitations, examples, and current specs aligned with implementation.
- Keep one canonical explanation and link to deeper scenarios; do not duplicate walkthroughs.
- Treat reeve-test as an evolving harness and cite actual scenario coverage and source pins.

### Documentation validation

Run `mise run docs-check` for local links, heading anchors, complete example configurations, workflow inputs, and representative stack/auth selectors.
Run `mise run policy-example` for the synthetic Conftest recipe; it needs Conftest 0.70.0 and Python 3.

Behavior changes should update the current spec, relevant guide/reference, and affected examples together.
Keep historical proposals separate, and record the source commit/run behind screenshots and acceptance claims.

## Dev setup

```bash
mise install      # installs go, golangci-lint, govulncheck, gosec, hk,
                  # pkl, goreleaser, openspec - plus wires git hooks
mise run check    # one-shot: fmt + vet + lint + vuln + sec + test
```

Git hooks installed by `mise install` via the `postinstall` hook in
`mise.toml` → `hk install --mise`. Hooks defined in `hk.pkl`:

- **pre-commit:** `go fmt`, `go vet`, `golangci-lint --fix`
- **pre-push:** `go test -race`, `govulncheck`, `gosec`

### First push on a fresh clone

hk's pre-push diffs against `refs/remotes/origin/HEAD`, which doesn't
exist until the remote has an upstream branch. On a brand-new repo:

```bash
git push --no-verify                  # bypass hk for the initial push
git remote set-head origin --auto     # seed origin/HEAD
git push                              # subsequent pushes run hooks cleanly
```

## Releasing

Two ways to cut a release. Both end in the same GoReleaser pipeline
(`.github/workflows/release.yml`), and both build and sign on the version
tag ref, so the cosign identity always names `refs/tags/vX.Y.Z`.

- **Dispatch (preferred):** run the `release` workflow on `master` from the
  Actions tab and pick a bump (`patch`, `minor`, `major`). This produces two
  runs:
  1. The run on `master` computes the next version from the latest stable
     tag, pushes the tag, and dispatches the workflow on that tag. It does
     not build or sign.
  2. The run on `refs/tags/vX.Y.Z` builds, signs, and publishes.
- **Tag push:** `git tag vX.Y.Z && git push origin vX.Y.Z`. Use this for
  prereleases (`v1.0.0-rc1`) or an exact version.

Every run starts with a `check` job that runs `mise run check`. The tag job
and the release job both wait for it, so a red check pushes no tag and
publishes nothing. A tag whose commit is not on `master` is refused.

A dispatch on any other branch is refused. A dispatch on an existing version
tag runs only the check and release jobs.

If the first run pushes the tag but cannot start the second run, it fails
with the tag name. The tag exists with no release. Start the release run on
it by hand:

```bash
gh workflow run release.yml --ref vX.Y.Z
```

Do not dispatch on `master` again: it would compute the next version and
skip the orphaned one.

The pipeline builds binaries, signs checksums with cosign, publishes the
GitHub Release, pushes the Docker image, updates the Homebrew cask, and
moves the floating major tag (`v0`, `v1`). Prerelease tags skip the cask
and the major tag.

### GitHub Actions Marketplace

- One-time setup: accept the GitHub Marketplace Developer Agreement, then
  publish one release from the GitHub UI with the "Publish this Action to
  the GitHub Marketplace" checkbox ticked.
- Marketplace publication is a manual UI step per release: edit the
  pipeline-created release and tick the Marketplace checkbox. GitHub has no
  supported API for this step.
- Draft releases cannot be published to the Marketplace, which is why
  `.goreleaser.yaml` sets `draft: false`.
- Marketplace requirements: `action.yml` at the repo root with unique
  `name` and `branding`, a README, and a public repo.
