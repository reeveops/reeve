# Design: break-glass justification checks

## Context

`run.Apply` rejects an empty break-glass justification as its first step,
before it fetches the PR. The comment command path (`ParseCommand`) rejects an
empty quoted string earlier still and posts a usage comment. Neither path
checks length or content.

## Decisions

### One pure check in core

`breakglass.CheckJustification(policy, justification)` returns `nil` or a
`*JustificationError`. Rules are evaluated in this order:

| Order | Rule | Refused when |
| --- | --- | --- |
| 1 | `empty` | nothing is left after trimming whitespace |
| 2 | `banned` | the normalized justification equals a normalized banned phrase |
| 3 | `min_length` | the trimmed justification has fewer runes than `MinLength` |

Banned runs before length so `"n/a"` is reported as the banned phrase it is,
not only as too short. Length counts Unicode code points (runes), not bytes,
so a non-English reason is not penalized.

The error carries `Rule`, `MinLength`, `Length` and `Phrase`. Callers branch on
`Rule` with `errors.As`, never on the message.

### Normalization for banned phrases

Both the justification and each phrase are lowercased, stripped of every
Unicode punctuation rune, and have whitespace collapsed to single spaces and
trimmed. `"N/A."`, `"n/a"` and `"na"` all normalize to `na`. Only a whole-string
match refuses: `"fix the LB target group"` is not refused by `fix`.

A configured phrase that normalizes to the empty string (for example `"..."`)
would match nothing useful, so config validation rejects it at load.

### `banned: default` or a list

`banned` decodes from a YAML scalar or a sequence:

- `banned: default` uses `breakglass.DefaultBanned`.
- `banned: [because, n/a]` uses exactly that list.
- Any other scalar fails at load with a message naming both forms.

One setting enables the example list, and a team that wants its own list
writes it out. The flag mirrors this: `--justification-banned default` or
`--justification-banned "because,n/a"`.

### Defaults and precedence

| Setting | Unset | Effect |
| --- | --- | --- |
| `min_length` | `10` | `0` disables the length check; negative fails at load |
| `banned` | none | opt-in |

A CLI flag, when passed, replaces the config value for that run. The default
policy applies even when the `break_glass:` block is absent. In that case
authorization still fails with "not configured" after a justification that
passes.

### Where the check runs

In `run.Apply`, in place of the existing empty check: before trigger-mode
handling, `GetPR`, locks, credentials and the engine. A refusal:

1. logs one `slog.Warn("break-glass refused", ...)` line with `rule`,
   `min_length`, `length`, `banned_phrase`, `pr`, and the redacted reason
   and justification;
2. posts the comment from `render.BreakGlassRefused` through the same
   redactor;
3. returns a `RefusalError` (source `break_glass`, blocked) wrapping
   `break-glass refused: <reason>`, so the CLI exits nonzero.

When the comment is delivered, the error is marked `Reported`, so Apply's
deferred refusal reporter and the command's failure reporter
(refusal-log-and-comment) do not post it a second time. A failed comment post
is logged and does not change the outcome: the run is still refused, the error
is not marked `Reported`, and the deferred reporter retries the comment on the
apply timeline.

### Message

The comment is one line, and the log `reason` carries the same text:

> ⛔ **Break-glass refused:** the justification is 3 characters. The minimum
> is 10. Write a real reason of at least 10 characters, then comment
> `/reeve breakglass "<reason>" apply` again.

## Alternatives considered

- **Check in `cmd/reeve` after parsing.** Rejected: the `--justification` flag
  path would need a second copy, and `cmd` does not own the redactor.
- **Substring matching for banned phrases.** Rejected: `"fix the LB"` is a
  real reason. A whole-string match targets low-effort input only.
- **Banned list on by default.** Rejected: the maintainer wants risky or
  opinionated policy off until a team opts in.
