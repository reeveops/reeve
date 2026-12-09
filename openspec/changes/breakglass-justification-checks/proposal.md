# breakglass-justification-checks

## Why

Break-glass skips approvals, and by default freeze windows too. The only thing
it asks for in return is a justification, and today reeve rejects only an empty
or whitespace-only one. `"x"`, `"fix"` and `"asap"` all pass and land in the
audit record as the reason for an emergency override. A reviewer reading that
record the next morning learns nothing.

## What

Two checks run on the justification, next to the existing empty check, before
any lock, credential or engine call:

1. **Minimum length.** On by default at 10 characters after trimming
   whitespace. `"prod is down"` (12) passes. Set with
   `break_glass.justification.min_length` or `--justification-min-length`.
   `0` turns the length check off; the empty check stays.
2. **Banned phrases.** Off by default. `break_glass.justification.banned`
   takes a list of phrases, or `default` for the shipped example list
   (`because`, `n/a`, `na`, `needed`, `fix`, `urgent`, `asap`). A
   justification is refused when it consists only of a banned phrase,
   ignoring case, surrounding whitespace and punctuation. Set with
   `--justification-banned` as well.

A refusal fails closed and says the same thing in two places: one structured,
redacted CI log line and one short PR comment line. Each names what was
refused, the rule (minimum length N, or banned phrase X) and the fix: write a
real reason of at least N characters.

## Scope

- `internal/core/breakglass`: `JustificationPolicy`, `CheckJustification`,
  `JustificationError`, and the default banned list. Pure.
- `internal/core/render`: the refusal comment, with golden files.
- `internal/config/schemas`: `break_glass.justification` with `min_length` and
  `banned` (`default` or a list).
- `internal/config`: load-time validation (negative `min_length`, a banned
  phrase that is empty after normalization).
- `internal/run`: resolve the policy, check before `GetPR`, log and comment
  the refusal.
- `cmd/reeve`: `--justification-min-length` and `--justification-banned`.
- `docs/break-glass.md`, `docs/configuration.md`.

## Impact

- **Behavior change for existing break-glass users:** a justification shorter
  than 10 characters that is accepted today is refused. The fix is to write a
  longer reason, or set `break_glass.justification.min_length` lower (`0`
  restores the old behavior). This is an intentional default change, called
  out in the release notes.
- No config key is renamed or removed. Every existing config still loads.
- The banned list is opt-in and off by default.
- An empty or whitespace-only justification passed to `reeve run apply`
  directly now also gets a PR comment, not only an error.
