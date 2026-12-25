# Design

## Configuration

```yaml
approvals:
  chain: standard        # standard | reeve_config_first | codeowners
```

```yaml
approvals:
  chain: [reeve_config, codeowners, maintain]   # custom order
```

`approvals.chain` accepts either a preset name or a non-empty list of source
names. Omitted means `standard`. Load fails, naming the key, the value, and
the accepted names, when:

- a preset name is unknown,
- a list entry is unknown or repeated,
- the list is empty.

Terminal sources (`write`, `maintain`, `admin`, `associations`) always
decide, so entries after one are unreachable. `reeve lint` warns about
unreachable entries; load does not fail.

The CLI flag `--approval-chain` takes a preset name or a comma-separated list
and is validated the same way.

## Evaluation

The chain is evaluated per actor and per target stack:

1. Walk the sources in order.
2. A list source (`codeowners`, `reeve_config`) that names nobody for the
   stack is skipped.
3. The first source that names anyone decides: the actor is authorized only
   if that source includes them.
4. If every source is skipped, the actor is denied.

Source details:

- `codeowners`: for the PR's changed files that belong to the stack, the
  last matching CODEOWNERS rule per file gives its owners (the existing
  rule: a final ownerless rule leaves the file unowned). The source names
  the union of owners across those files. Team owners are expanded through
  the VCS adapter.
- `reeve_config`: the stack's effective approver list, resolved exactly as
  approval counting resolves it (`default.approvers` unioned with every
  matching `stacks.<pattern>.approvers`). Team entries are expanded through
  the VCS adapter.
- `write`, `maintain`, `admin`: the actor's repository permission, read from
  the collaborator-permission API (see below), meets the level.
- `associations`: the actor's `author_association` is in
  `allowed-associations`.

### Targets

A command's targets are the stacks it acts on: an explicit stack argument,
or the PR's affected stacks. The actor must be authorized for a stack before
reeve acts on it. Unauthorized stacks are refused with the trace; authorized
stacks proceed, the same way a per-stack gate block works today.

A PR that affects no stacks is evaluated with no files and no stack:
`codeowners` names nobody, and `reeve_config` uses `default.approvers` only.

A `/reeve approve` comment counts toward a stack only if its author is
authorized for that stack.

`/reeve help` is not gated by the chain. `/reeve breakglass` is authorized by
`break_glass.authorized`, unchanged, and does not consult the chain.

### Fail closed, never fall through

A source that cannot be evaluated denies the actor for that stack and stops
the walk. It is never skipped, because skipping would hand the decision to a
later, usually broader, source. Examples:

- CODEOWNERS exists but cannot be read or parsed.
- A team in CODEOWNERS or `approvers` cannot be expanded.
- The collaborator-permission API errors or returns a response the mapping
  cannot interpret.

The denial names the source, the stack, and what failed.

### Trusted inputs

The chain must not be changeable by the PR it gates. `approvals.chain` and the
`approvers` lists are read from the PR's base commit. CODEOWNERS is read from
the latest commit of the default branch, as it is today. None of them is read
from the PR HEAD. A PR that edits CODEOWNERS or `.reeve/shared.yaml` changes
who is authorized only after it merges.

This gate reads the chain and the `approvers` lists from the base commit on
its own, so it does not wait for the `trusted-config-source` change. When that change is
implemented, the gate reads those two from the same trusted revision it
resolves. CODEOWNERS keeps coming from the default branch.

If the base commit has no `.reeve/shared.yaml` (first setup), the chain is
`standard` and `reeve_config` names nobody.

### Precedence

The effective chain resolves: `--approval-chain` flag, then the trusted
`approvals.chain` key, then the `standard` default. The log names the source
of the effective chain.

A flag from an untrusted caller or comment surface may not replace a chain
set in trusted configuration. That attempt fails closed, naming the
`untrusted-invocation-cannot-override-approval-chain` rule, the configured
chain, and the attempted chain. Trusted invocations keep normal flag
precedence.

## Repository permission lookup

Used only by the `write`, `maintain`, and `admin` sources, so a chain decided
by `codeowners` or `reeve_config` makes no permission call.

The REST collaborator-permission endpoint
(`GET /repos/{owner}/{repo}/collaborators/{username}/permission`) answers in
one request. The level is read from `user.permissions`:

- `admin` → admin
- `maintain` (with `admin` false) → maintain
- `push` → write
- triage, pull-only, or no flags → below every level

GitHub documents that this hash carries the base role permissions, and a
custom repository role is built on a base role, so a custom-role holder maps
through the base role. `role_name` is recorded in traces and audit records
but never used as the level. The legacy top-level `permission` string is not
used.

A missing `user.permissions` object, a `null` collaborator, or an unparseable
response fails closed, naming what was seen. A 404 means no relation:
below every level. The lookup is cached per login per invocation.

## Refusal output

Every denial fails closed and is written to both the CI log and the PR
comment, through redaction. Both carry the same facts in one short line per
stack: actor, stack, deciding or failed source, reason, next step.

```text
@alice not authorized for payments/prod: reeve_config decided, @alice is not in @org/payments-leads. Next: be added to approvers on the base branch, or ask an approver to run /reeve apply.
```

The log line is structured (`actor`, `stack`, `source`, `reason`, `next`)
so it can be searched. An ignored `/reeve approve` is logged the same way and
listed as ignored in the approval section of the comment.

`/reeve explain` shows the full walk: each source, whether it was skipped,
which source decided, and why. Example:

```text
approvals.chain: standard (from shared.yaml)
  payments/prod
    codeowners    skipped: no owners for changed files
    reeve_config  decided: approvers @org/payments-leads; @alice is not a member
  → denied
```

## Ordering with existing gates

The action's `allowed-associations` prefilter still runs first during
dispatch, with unchanged defaults and messages. The chain runs in the binary
after stack selection, because it needs the changed files and stacks.
