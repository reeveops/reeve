#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ACTION_FILE="$SCRIPT_DIR/../actions/reeve/action.yml"

fail() {
  echo "$1" >&2
  exit 1
}

run_script() {
  awk '
    $0 == "    - name: Run reeve" { found = 1; next }
    found && /^    - name: / { exit }
    found && $0 == "      run: |" { body = 1; next }
    body { sub(/^        /, ""); print }
  ' "$ACTION_FILE"
}

WORK=$(mktemp -d)
cleanup() {
  if [[ -f "$WORK/reeve.pid" ]]; then
    kill -KILL "$(cat "$WORK/reeve.pid")" 2>/dev/null || true
  fi
  rm -rf "$WORK"
}
trap cleanup EXIT

run_script > "$WORK/step.sh"
[[ -s "$WORK/step.sh" ]] || fail "could not extract the Run reeve step script"

cat > "$WORK/reeve" <<'FAKE'
#!/usr/bin/env bash
echo $$ > "$FAKE_DIR/reeve.pid"
trap 'echo INT > "$FAKE_DIR/signal"; exit 130' INT
trap 'echo TERM > "$FAKE_DIR/signal"; exit 143' TERM
while :; do sleep 0.05; done
FAKE
chmod +x "$WORK/reeve"

check_command() {
  local cmd="$1" event="$2" sig="$3"
  rm -f "$WORK/reeve.pid" "$WORK/signal"
  printf '{"pull_request":{"number":7},"issue":{"number":7,"pull_request":{}}}' > "$WORK/event.json"

  set -m
  FAKE_DIR="$WORK" \
    REEVE_BIN="$WORK/reeve" \
    REEVE_INPUT_ROOT="$WORK" \
    REEVE_INPUT_EXTRA_ARGS="" \
    REEVE_DISPATCH_COMMAND="$cmd" \
    REEVE_DISPATCH_AUTO_ARGS="[]" \
    REEVE_DISPATCH_UNLOCK_REF="" \
    REEVE_DISPATCH_BREAK_GLASS="false" \
    REEVE_WORKLOAD_SHA="" \
    REEVE_WORKLOAD_IS_PR="false" \
    GITHUB_EVENT_NAME="$event" \
    GITHUB_EVENT_PATH="$WORK/event.json" \
    bash "$WORK/step.sh" >/dev/null 2>&1 &
  local step_pid=$!
  set +m

  for _ in $(seq 100); do
    [[ -s "$WORK/reeve.pid" ]] && break
    sleep 0.05
  done
  [[ -s "$WORK/reeve.pid" ]] || fail "$cmd: fake reeve never started"

  kill "-$sig" "$step_pid"

  for _ in $(seq 40); do
    [[ -f "$WORK/signal" ]] && break
    sleep 0.05
  done
  kill -KILL "$(cat "$WORK/reeve.pid")" 2>/dev/null || true
  kill -KILL "$step_pid" 2>/dev/null || true
  wait "$step_pid" 2>/dev/null || true

  [[ -f "$WORK/signal" ]] || fail "$cmd: SIG$sig sent to the step shell never reached reeve"
}

for sig in INT TERM; do
  check_command "preview" pull_request "$sig"
  check_command "run preview" issue_comment "$sig"
  check_command "approved" pull_request_review "$sig"
  check_command "ready" pull_request "$sig"
  check_command "apply" issue_comment "$sig"
  check_command "refresh" issue_comment "$sig"
  check_command "pr-help" issue_comment "$sig"
  check_command "run explain" issue_comment "$sig"
  check_command "drift run" schedule "$sig"
done

echo "action signal tests passed"
