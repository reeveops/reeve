# Design

## One value, two sinks

A per-stack result is a `summary.StackSummary`. Two fields are added:
`Next` (rendered) and `Source` (logged only). `internal/run.reportStack`
fills `Next` from the failing gate when the caller did not set one, writes
the log line, and returns the summary the comment renders. The log reason is
the redacted error with all its lines joined by "; " and clamped to 500
characters (`render.OneLine`), so a multi-line error such as a YAML error
keeps the line number and the problem; the comment keeps the full redacted
error. Because both sinks come from one value, they
cannot disagree.

Every `summaries = append(...)` in the apply and refresh loops, and every
failing return in `runPreviewOne`, goes through `reportStack`, so a new
failure path cannot skip the log by accident.

## Run-level refusals

`Apply` defers `reportApplyRefusal`, which runs for any error returned with
no output. `RefusalError` carries `Source`, `Next`, `Blocked` (Warn instead
of Error) and `Reported` (the refusing code already wrote both sinks, such as
the malformed break-glass comment or the explain unknown-stack comment). The
error message is unchanged, so `errors.Is` and existing messages still hold.

## Commands

`cmd/reeve.failureReporter` is created first in each PR-triggered command
and deferred. The command moves it through stages (`vcs`, `config`, `bucket`,
`engine`, `setup`, `run`); each stage has one next step. Once the command
hands off to a run that reports its own failures, the stage is `delegated`
and the reporter writes nothing. If a command fails before its client
exists, the reporter builds a fallback client with no config. That client
posts only when `--comment-author` or the token names the comment author.
Otherwise only the log line is written. After a successful run the command
deletes its failure comment from an earlier run.

## Redaction

Every reason and next step goes through `internal/core/redact` before either
sink. `main` prints the final error through the default redactor and keeps
the `Error: ` prefix that the action's unlock arm matches.
