# upsert-comment-own-author

## Why

`UpsertComment` matched any comment whose body contained the marker and rewrote it.
A comment that quotes the marker, such as a maintainer quoting reeve's board, was overwritten.
Someone else's text was replaced under reeve's name.

## What

The GitHub adapter edits a marker comment only when the comment's author is reeve's own login.
A marker comment by another author is left alone and logged with its author, and reeve creates its own comment.
Login comparison is case-insensitive, as GitHub logins are.

The adapter resolves its login in this order:

1. `--comment-author`, which the workflow sets.
2. `comments.author`, only on a PR that changes no `.reeve/*.yaml` or `.reeve/*.yml` file.
3. `github-actions[bot]`, when the action reports that `github-token` is the runner's default `github.token`.
4. The login the GitHub `/user` API returns for the token.

The PR head can edit `comments.author`. Without a check, a PR that names another account there makes reeve edit that account's comments.
The adapter lists the PR's changed files before it uses the value.
It skips the value when any `.reeve` config file changed, the listing fails, or the list reaches GitHub's 3000-file limit.

When no source resolves, the write is refused with a typed error that names `comments.author` and `--comment-author`.
The adapter never guesses a login, because a wrong login posts a duplicate comment on every run.

The commands pass both settings to the client as constructor options, not through the process environment.

## Scope

- `internal/vcs/github/client.go`: the author check, the resolution order, and the constructor options.
- `cmd/reeve`: every GitHub client receives the author options. `ready`, `pr-help`, and `explain` register `--comment-author`.
- `.github/actions/reeve/action.yml`: sets `REEVE_TOKEN_IS_DEFAULT`.
- `docs/configuration.md` and `docs/github-actions.md`.

## Impact

- New optional key `comments.author` and flag `--comment-author`. Both are empty by default.
- The default Actions token needs no configuration.
- A custom token whose `/user` call fails needs `comments.author` or `--comment-author`. Without either, reeve refuses to write comments.
- One duplicate comment appears if the token's login changes between runs.
