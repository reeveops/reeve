# VCS - deltas

## MODIFIED Requirements

### Requirement: Comment upserts edit only reeve's own comments

A marker-based comment upsert MUST edit a comment only when the comment's author is reeve's own login.
Login comparison MUST be case-insensitive.
A comment by another author that contains the marker MUST be left alone and logged with its author.
Reeve MUST then create its own comment.

The adapter MUST resolve its login in this order, highest first:

1. `--comment-author`.
2. `comments.author`, only when the PR changes no `.reeve/*.yaml` or `.reeve/*.yml` file.
3. `github-actions[bot]`, when the action reports that `github-token` is the runner's default `github.token`. The adapter MUST NOT call `/user` in this case.
4. The login that `/user` returns for the token.

The adapter MUST skip `comments.author` when the PR's changed files cannot be listed.
GitHub lists at most 3000 PR files. The adapter MUST also skip the value when the list reaches that limit, because a config change can be past it.
It MUST log the reason when it skips the value.

The adapter MUST NOT guess a login.
When no source resolves, the upsert MUST fail closed. No comment is edited or created.
The failure MUST be typed and MUST name `comments.author` and `--comment-author`.

Every command that builds a GitHub client MUST pass both settings to the client at construction.

#### Scenario: A foreign comment quoting the marker

- **GIVEN** a PR comment by a maintainer whose body contains one of reeve's markers
- **WHEN** the adapter upserts a board under that marker
- **THEN** the maintainer's comment is unchanged
- **AND** reeve creates its own comment and logs the other author

#### Scenario: A PR names another account in its own config

- **GIVEN** `comments.author: victim` in a `.reeve/shared.yaml` that the PR changes
- **AND** a marker comment written by `victim`
- **WHEN** the adapter upserts that marker
- **THEN** the adapter skips `comments.author` and logs `comments.author not used`
- **AND** the comment by `victim` is unchanged

#### Scenario: comments.author on a PR that leaves config alone

- **GIVEN** `comments.author: reeve-bot[bot]` and a PR that changes no `.reeve` config file
- **WHEN** the adapter upserts a marker comment written by `reeve-bot[bot]`
- **THEN** the adapter edits that comment

#### Scenario: The changed files cannot be listed

- **GIVEN** `comments.author` is set and the PR file listing fails
- **WHEN** the adapter upserts a marker comment
- **THEN** the adapter skips `comments.author` and continues with the next source

#### Scenario: The file list reaches the GitHub limit

- **GIVEN** `comments.author` is set and the PR file listing returns 3000 files
- **WHEN** the adapter upserts a marker comment
- **THEN** the adapter skips `comments.author` and continues with the next source

#### Scenario: The flag outranks config

- **GIVEN** `--comment-author reeve-bot[bot]` and `comments.author: other[bot]`
- **WHEN** the adapter upserts a marker comment
- **THEN** it matches `reeve-bot[bot]` and does not list the PR's files

#### Scenario: The default Actions token with no configuration

- **GIVEN** `github-token` is the runner's default `github.token` and no author setting exists
- **WHEN** the adapter upserts a marker comment
- **THEN** the login is `github-actions[bot]`
- **AND** the adapter edits reeve's own comment without calling `/user`

#### Scenario: A custom token whose login cannot be resolved

- **GIVEN** a custom token, no author setting, and a failing `/user`
- **WHEN** the adapter upserts a marker comment
- **THEN** the upsert fails with the typed refusal naming `comments.author` and `--comment-author`
- **AND** no comment is edited or created

#### Scenario: GitHub returns a different login case

- **GIVEN** the resolved login is `reeve-bot[bot]`
- **AND** the existing marker comment's author is `Reeve-Bot[bot]`
- **WHEN** the adapter upserts that marker
- **THEN** it edits the existing comment instead of creating a duplicate
