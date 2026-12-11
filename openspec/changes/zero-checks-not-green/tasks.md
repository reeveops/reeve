# zero-checks-not-green - tasks

- [x] 1. Zero check runs + zero statuses denies with the full refusal naming SHA, rule, and opt-out key
- [x] 2. `preconditions.allow_zero_checks` opt-out + `--allow-zero-checks` CLI flag (apply and explain)
- [x] 3. Failing-check detail becomes the gate reason on the PR comment
- [x] 4. Tests: zero denies by default; opt-out passes; statuses-present is not the zero case; gate reason carries the refusal
- [x] 5. Ignore `allow_zero_checks` on a PR that changes `.reeve` config or lists 3000 or more files, and name it in the refusal
