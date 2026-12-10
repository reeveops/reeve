#!/usr/bin/env bash
set -euo pipefail

run=false
command=""
auto_args='[]'
unlock_ref=""
break_glass=false

append_arg() {
  auto_args=$(jq -cn --argjson current "$auto_args" --arg value "$1" '$current + [$value]')
}

emit() {
  {
    printf 'run=%s\n' "$run"
    printf 'command=%s\n' "$command"
    printf 'auto_args=%s\n' "$auto_args"
    printf 'unlock_ref=%s\n' "$unlock_ref"
    printf 'break_glass=%s\n' "$break_glass"
  } >> "$GITHUB_OUTPUT"
}

skip() {
  printf '%s\n' "$1"
  run=false
  command=""
  auto_args='[]'
  unlock_ref=""
  break_glass=false
  emit
  exit 0
}

# refuse fails the dispatch: the command never runs downstream.
#
# Unknown comment arguments used to be silently ignored, so a typo like
# --dry-rnu turned a dry run into a writing command. Every verb now accepts
# an exact argument set; the first token outside it refuses the command,
# naming the argument and everything the verb accepts. Failing this script
# makes the job red - the refusal is in the job log, in the place the
# commenter is looking - and the refusal is ALSO posted as a reply on the
# PR when the posting context is available, because the commenter watches
# the PR, not the job log.
#
# The PR reply is best effort: a posting failure never changes the refusal
# outcome (the job stays red either way); it only loses the convenience
# reply. The token is never echoed or logged.
refuse() {
  refuse_reason "$1" "unknown argument \`$(safe_token "$2")\`. Accepted: $3."
}

# safe_token makes commenter text safe to quote in a PR comment: no backtick
# can close the code span, no @ can mention anyone, and it stays short.
safe_token() {
  local tok="${1//\`/}"
  tok="${tok//@/}"
  printf '%s' "${tok:0:64}"
}

refuse_reason() {
  local reason="/reeve $1 refused: $2 Nothing ran."
  printf '%s\n' "$reason" >&2
  post_refusal_reply "$reason"
  exit 1
}

# post_refusal_reply posts the refusal text as a PR comment reply when the
# posting context is available (token, PR number). Failures warn and return;
# the caller is refusing the command regardless.
post_refusal_reply() {
  local body="$1"
  if [[ -z "${REEVE_REFUSAL_TOKEN:-}" || -z "${GITHUB_REPOSITORY:-}" || -z "${GITHUB_EVENT_PATH:-}" ]]; then
    return 0
  fi
  local number
  number=$(jq -r '.issue.number // .pull_request.number // empty' < "$GITHUB_EVENT_PATH" 2>/dev/null || true)
  if [[ -z "$number" ]]; then
    return 0
  fi
  if ! curl -sf -X POST \
    -H "Authorization: Bearer $REEVE_REFUSAL_TOKEN" \
    -H "Accept: application/vnd.github+json" \
    "${GITHUB_API_URL:-https://api.github.com}/repos/$GITHUB_REPOSITORY/issues/$number/comments" \
    -d "$(jq -n --arg b "$body" '{body:$b}')" > /dev/null 2>&1; then
    printf 'warning: could not post the refusal reply on PR #%s\n' "$number" >&2
  fi
}

authorized_association() {
  local association
  association=$(printf '%s' "$1" | tr '[:lower:]' '[:upper:]')
  local allowed
  IFS=',' read -ra entries <<< "${REEVE_ALLOWED_ASSOCIATIONS:-OWNER,MEMBER,COLLABORATOR}"
  for allowed in "${entries[@]}"; do
    allowed=$(printf '%s' "$allowed" | tr -d '[:space:]' | tr '[:lower:]' '[:upper:]')
    if [[ -n "$allowed" && "$allowed" == "$association" ]]; then
      return 0
    fi
  done
  return 1
}

accepted_prefix() {
  local prefix
  IFS=',' read -ra prefixes <<< "${REEVE_COMMAND_PREFIXES:-/reeve}"
  for prefix in "${prefixes[@]}"; do
    prefix=$(printf '%s' "$prefix" | tr -d '[:space:]')
    if [[ -n "$prefix" && "$prefix" == "$1" ]]; then
      return 0
    fi
  done
  return 1
}

# gate_explicit_command <comment|review> applies the bot guard and the
# association allowlist to an explicit command input on a comment event.
gate_explicit_command() {
  local obj="$1" actor_type actor_login association
  actor_type=$(jq -r --arg o "$obj" '.[$o].user.type // ""' < "$GITHUB_EVENT_PATH")
  actor_login=$(jq -r --arg o "$obj" '.[$o].user.login // ""' < "$GITHUB_EVENT_PATH")
  if [[ "$actor_type" == "Bot" || "$actor_login" == *"[bot]" ]]; then
    printf '%s refused: @%s is a bot (self-trigger guard); only a human may pass command.\n' "${REEVE_INPUT_COMMAND}" "${actor_login}" >&2
    exit 1
  fi
  association=$(jq -r --arg o "$obj" '.[$o].author_association // "NONE"' < "$GITHUB_EVENT_PATH")
  if ! authorized_association "$association"; then
    printf '%s refused: @%s has association %s; allowed: %s.\n' "${REEVE_INPUT_COMMAND}" "${actor_login}" "$association" "${REEVE_ALLOWED_ASSOCIATIONS:-OWNER,MEMBER,COLLABORATOR}" >&2
    exit 1
  fi
}

if [[ -n "${REEVE_INPUT_COMMAND:-}" ]]; then
  if [[ "$REEVE_INPUT_COMMAND" == *$'\n'* || "$REEVE_INPUT_COMMAND" == *$'\r'* ]]; then
    printf 'command input must be a single line\n' >&2
    exit 1
  fi
  # An explicit command used to return before every actor check: the caller
  # was assumed trusted. On comment events it now passes the same bot and
  # association gates as a comment command, so an explicit command can no
  # longer smuggle a run past the authorization a comment command would get.
  # Other events (workflow_dispatch, schedule, push) keep dispatching
  # unchanged: their caller is the workflow, not a comment.
  case "${GITHUB_EVENT_NAME:-}" in
    issue_comment) gate_explicit_command comment ;;
    pull_request_review) gate_explicit_command review ;;
  esac
  run=true
  command="$REEVE_INPUT_COMMAND"
  emit
  exit 0
fi

case "${GITHUB_EVENT_NAME:-}" in
  pull_request_review)
    review_action=$(jq -r '.action // ""' < "$GITHUB_EVENT_PATH")
    if [[ "$review_action" != "submitted" ]]; then
      skip "pull_request_review action '$review_action' does not trigger reeve - skipping."
    fi
    if [[ "${REEVE_RUN_ON_APPROVAL:-false}" != "true" ]]; then
      skip "pull_request_review dispatch is opt-in (run-on-approval is not 'true') - skipping."
    fi
    review_state=$(jq -r '.review.state // ""' < "$GITHUB_EVENT_PATH")
    if [[ "$review_state" != "approved" ]]; then
      skip "Review state '$review_state' - skipping."
    fi
    association=$(jq -r '.review.author_association // "NONE"' < "$GITHUB_EVENT_PATH")
    if ! authorized_association "$association"; then
      skip "Reviewer not authorized (association: $association) - skipping."
    fi
    command="approved"
    ;;

  pull_request)
    action=$(jq -r '.action // ""' < "$GITHUB_EVENT_PATH")
    case "$action" in
      opened|reopened|synchronize)
        command="preview"
        ;;
      ready_for_review)
        command="ready"
        ;;
      closed)
        merged=$(jq -r '.pull_request.merged // false' < "$GITHUB_EVENT_PATH")
        if [[ "$merged" != "true" ]]; then
          skip "pull_request closed without merge - skipping."
        fi
        command="apply"
        append_arg "--trigger-source"
        append_arg "merge"
        ;;
      *)
        skip "pull_request action '$action' does not trigger reeve - skipping."
        ;;
    esac
    ;;

  issue_comment)
    comment_action=$(jq -r '.action // ""' < "$GITHUB_EVENT_PATH")
    if [[ "$comment_action" != "created" ]]; then
      skip "issue_comment action '$comment_action' does not trigger reeve - skipping."
    fi
    if [[ "$(jq -r 'has("issue") and (.issue.pull_request != null)' < "$GITHUB_EVENT_PATH")" != "true" ]]; then
      skip "Comment is not attached to a pull request - skipping."
    fi
    author_type=$(jq -r '.comment.user.type // ""' < "$GITHUB_EVENT_PATH")
    author_login=$(jq -r '.comment.user.login // ""' < "$GITHUB_EVENT_PATH")
    if [[ "$author_type" == "Bot" || "$author_login" == *"[bot]" ]]; then
      skip "Comment authored by bot '$author_login' - skipping (self-trigger guard)."
    fi
    comment_body=$(jq -r '.comment.body // ""' < "$GITHUB_EVENT_PATH")
    comment_body=${comment_body//$'\r'/}
    first_line=${comment_body%%$'\n'*}
    read -r prefix verb rest <<< "$first_line"
    if ! accepted_prefix "${prefix:-}"; then
      skip "Not a reeve command, skipping."
    fi
    association=$(jq -r '.comment.author_association // "NONE"' < "$GITHUB_EVENT_PATH")
    if ! authorized_association "$association"; then
      skip "Commenter not authorized to run reeve commands (association: $association) - skipping."
    fi
    case "${verb:-}" in
      apply|up)
        command="apply"
        append_arg "--trigger-source"
        append_arg "comment"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          case "$tok" in
            --force|force)
              append_arg "--force"
              ;;
            --refresh)
              append_arg "--refresh"
              ;;
            *)
              refuse "${verb}" "$tok" "--force, force, --refresh"
              ;;
          esac
        done
        ;;
      refresh)
        command="refresh"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          case "$tok" in
            --dry-run|dry-run)
              append_arg "--dry-run"
              ;;
            --all|all)
              append_arg "--all"
              ;;
            *)
              refuse "${verb}" "$tok" "--dry-run, dry-run, --all, all"
              ;;
          esac
        done
        ;;
      ready)
        command="ready"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          refuse "${verb}" "$tok" "(no arguments)"
        done
        ;;
      approve)
        command="approved"
        ;;
      breakglass)
        command="apply"
        append_arg "--break-glass"
        break_glass=true
        ;;
      preview|plan)
        command="preview"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          refuse "${verb}" "$tok" "(no arguments)"
        done
        append_arg "--plan-requested"
        ;;
      unlock)
        command="unlock"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          case "$tok" in
            --force|force)
              append_arg "--force"
              ;;
            -*)
              refuse "${verb}" "$tok" "--force, force, <project/stack> (at most one)"
              ;;
            */*)
              if [[ -n "$unlock_ref" ]]; then
                refuse "${verb}" "$tok" "--force, force, <project/stack> (at most one)"
              fi
              unlock_ref="$tok"
              ;;
            *)
              # A slash-less positional is ambiguous (stack? project?):
              # silently ignoring it unlocked every stack for the PR
              # instead of the one the commenter meant.
              refuse "${verb}" "$tok" "--force, force, <project/stack> (at most one)"
              ;;
          esac
        done
        ;;
      explain)
        command="run explain"
        read -r first second _ <<< "$rest"
        if [[ -n "${second:-}" ]]; then
          refuse "${verb}" "$second" "<project/stack> (at most one)"
        fi
        if [[ -n "${first:-}" && "$first" != -* ]]; then
          append_arg "--stack"
          append_arg "$first"
        elif [[ -n "${first:-}" ]]; then
          refuse "${verb}" "$first" "<project/stack> (at most one)"
        fi
        ;;
      help)
        command="pr-help"
        read -ra arg_tokens <<< "${rest:-}"
        for tok in ${arg_tokens[@]+"${arg_tokens[@]}"}; do
          refuse "${verb}" "$tok" "(no arguments)"
        done
        ;;
      *)
        skip "Unknown reeve command '${verb:-}', skipping."
        ;;
    esac
    ;;

  *)
    skip "Not a reeve event (${GITHUB_EVENT_NAME:-}), skipping."
    ;;
esac

run=true
emit
