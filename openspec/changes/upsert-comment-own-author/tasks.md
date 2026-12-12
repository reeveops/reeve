# upsert-comment-own-author - tasks

- [x] 1. Edit a marker comment only when its author is reeve's own login
- [x] 2. Leave other authors' marker comments alone, log the author, and create reeve's own comment
- [x] 3. Refuse the write with a typed error when no login resolves
- [x] 4. Compare logins case-insensitively
- [x] 5. Pass `--comment-author` and `comments.author` to the client as constructor options
- [x] 6. Use `comments.author` only on a PR that changes no `.reeve` config file
- [x] 7. Pass the author options at every GitHub client construction site
- [x] 8. Pin the action's default-token check with a test
- [x] 9. Skip `comments.author` when the PR file list reaches the 3000-file limit
