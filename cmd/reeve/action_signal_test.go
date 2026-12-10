//go:build unix

package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// fakeSignalReeve stands in for reeve. It records its arguments, then either
// prints FAKE_OUTPUT and exits with FAKE_STATUS, or (FAKE_WAIT=1) waits for a
// signal, records which one arrived, and exits with FAKE_SIGNAL_STATUS.
const fakeSignalReeve = `#!/bin/sh
printf '%s\n' "$@" > "$ARGS_OUT"
if [ "${FAKE_WAIT:-}" != 1 ]; then
  printf '%s\n' "$FAKE_OUTPUT"
  exit "$FAKE_STATUS"
fi
trap 'echo INT > "$SIGNAL_OUT"; exit "$FAKE_SIGNAL_STATUS"' INT
trap 'echo TERM > "$SIGNAL_OUT"; exit "$FAKE_SIGNAL_STATUS"' TERM
echo $$ > "$PID_OUT.tmp"
mv "$PID_OUT.tmp" "$PID_OUT"
while :; do sleep 0.05; done
`

// fakeCurl records each call so the unlock refusal comment can be counted.
const fakeCurl = `#!/bin/sh
echo call >> "$CURL_OUT"
`

const testRunURL = "https://github.example/o/r/actions/runs/9"

// actionStep is one run of the Run reeve step script against fakeSignalReeve.
type actionStep struct {
	command   string
	eventName string
	eventJSON string
	env       map[string]string
	// wait makes the fake block until signalled. sig is then sent to the step
	// shell once the fake is running.
	wait bool
	sig  syscall.Signal
	// signalStatus is the fake's exit status after a signal.
	signalStatus int
	// output and status are the fake's output and exit status when it does
	// not wait.
	output string
	status int
}

type actionResult struct {
	stepPID   int
	fakePID   int
	received  string
	args      []string
	exitCode  int
	output    string
	curlCalls int
}

func TestActionForwardsCancelSignals(t *testing.T) {
	t.Parallel()
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	tests := []struct {
		name      string
		command   string
		eventName string
		eventJSON string
		env       map[string]string
		wantArgs  []string
		// wantExec is false for unlock, which runs reeve in the background and
		// forwards the cancel as TERM.
		wantExec bool
	}{
		{name: "preview on pull_request", command: "preview", eventName: "pull_request", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "preview", "--pr", "7", "--run-url", testRunURL}},
		{name: "preview on issue_comment", command: "run preview", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "preview", "--pr", "7", "--run-url", testRunURL}},
		{name: "local preview", command: "preview", eventName: "workflow_dispatch", eventJSON: `{}`, wantExec: true,
			wantArgs: []string{"run", "preview", "--local", "--run-url", testRunURL}},
		{name: "approved", command: "approved", eventName: "pull_request_review", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "approved", "--pr", "7", "--run-url", testRunURL}},
		{name: "ready", command: "ready", eventName: "pull_request", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "ready", "--pr", "7", "--run-url", testRunURL}},
		{name: "apply", command: "apply", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "apply", "--pr", "7", "--run-url", testRunURL}},
		{name: "refresh", command: "refresh", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "refresh", "--pr", "7", "--run-url", testRunURL}},
		{name: "pr-help", command: "pr-help", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "pr-help", "--pr", "7"}},
		{name: "explain", command: "run explain", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true,
			wantArgs: []string{"run", "explain", "--pr", "7", "--run-url", testRunURL}},
		{name: "drift", command: "drift run", eventName: "schedule", eventJSON: `{}`, wantExec: true,
			wantArgs: []string{"drift", "run"}},
		{name: "unlock", command: "unlock", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`,
			wantArgs: []string{"locks", "unlock", "--pr", "7"}},
		{name: "unlock one stack", command: "unlock", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`,
			env:      map[string]string{"REEVE_DISPATCH_UNLOCK_REF": "dev/app"},
			wantArgs: []string{"locks", "unlock", "dev/app", "--pr", "7"}},
	}
	for _, tt := range tests {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(tt.name+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()
				// 42 is not 128+n, so a step that reports it got reeve's own
				// status and not the interrupted wait's.
				res := runActionStep(t, script, actionStep{
					command: tt.command, eventName: tt.eventName, eventJSON: tt.eventJSON, env: tt.env,
					wait: true, sig: sig, signalStatus: 42,
				})
				if tt.wantExec && res.fakePID != res.stepPID {
					t.Fatalf("reeve pid %d is not the step shell pid %d: the step must exec reeve", res.fakePID, res.stepPID)
				}
				wantSignal := "TERM"
				if tt.wantExec && sig == syscall.SIGINT {
					wantSignal = "INT"
				}
				if res.received != wantSignal {
					t.Fatalf("reeve received %q after %s, want %q", res.received, sig, wantSignal)
				}
				if !equalArgs(res.args, tt.wantArgs) {
					t.Fatalf("reeve args = %q, want %q", res.args, tt.wantArgs)
				}
				if res.exitCode != 42 {
					t.Fatalf("step exit code = %d, want reeve's status 42\n%s", res.exitCode, res.output)
				}
			})
		}
	}
}

func TestActionUnlockRelaysResult(t *testing.T) {
	t.Parallel()
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	tests := []struct {
		name          string
		output        string
		status        int
		wantExit      int
		wantCurlCalls int
	}{
		{name: "success", output: "released 1 lock", status: 0, wantExit: 0},
		{name: "failure keeps the status", output: "Error: blob store unavailable", status: 5, wantExit: 5},
		{name: "refusal posts a PR comment", output: "Error: stack looks mid-apply: re-run with --force", status: 3, wantExit: 0, wantCurlCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			res := runActionStep(t, script, actionStep{
				command: "unlock", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`,
				output: tt.output, status: tt.status,
			})
			if res.exitCode != tt.wantExit {
				t.Fatalf("step exit code = %d, want %d\n%s", res.exitCode, tt.wantExit, res.output)
			}
			if !strings.Contains(res.output, tt.output) {
				t.Fatalf("step output does not relay reeve's output %q:\n%s", tt.output, res.output)
			}
			if res.curlCalls != tt.wantCurlCalls {
				t.Fatalf("curl called %d times, want %d", res.curlCalls, tt.wantCurlCalls)
			}
		})
	}
}

// TestActionStartsReeveFromOneSite keeps every arm on the single exec. A new
// arm that runs reeve as a plain foreground child would bring back the bug
// where a cancelled job never reaches reeve.
func TestActionStartsReeveFromOneSite(t *testing.T) {
	t.Parallel()
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	var sites []string
	for _, line := range strings.Split(script, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "#") || !strings.Contains(trimmed, `"$REEVE_BIN"`) {
			continue
		}
		sites = append(sites, trimmed)
	}
	if len(sites) != 2 {
		t.Fatalf("Run reeve starts reeve from %d places, want 2 (the exec and the unlock arm):\n%s", len(sites), strings.Join(sites, "\n"))
	}
	var sawExec, sawUnlock bool
	for _, s := range sites {
		switch {
		case strings.HasPrefix(s, `exec "$REEVE_BIN" "${REEVE_ARGS[@]}"`):
			sawExec = true
		case strings.HasPrefix(s, `"$REEVE_BIN" locks unlock`) && strings.HasSuffix(s, "&"):
			sawUnlock = true
		}
	}
	if !sawExec || !sawUnlock {
		t.Fatalf("want one exec site and one background unlock call, got:\n%s", strings.Join(sites, "\n"))
	}
}

func equalArgs(got, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func runActionStep(t *testing.T, script string, step actionStep) actionResult {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	pidPath := filepath.Join(dir, "reeve.pid")
	signalPath := filepath.Join(dir, "signal")
	argsPath := filepath.Join(dir, "args")
	curlPath := filepath.Join(dir, "curl-calls")
	runnerTemp := filepath.Join(dir, "runner-temp")
	fakeBin := filepath.Join(dir, "bin")
	fake := filepath.Join(dir, "reeve")
	for _, d := range []string{runnerTemp, fakeBin} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(eventPath, []byte(step.eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte(fakeSignalReeve), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(fakeBin, "curl"), []byte(fakeCurl), 0o700); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		"PATH":                       fakeBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GITHUB_WORKSPACE":           dir,
		"GITHUB_EVENT_NAME":          step.eventName,
		"GITHUB_EVENT_PATH":          eventPath,
		"GITHUB_SERVER_URL":          "https://github.example",
		"GITHUB_REPOSITORY":          "o/r",
		"GITHUB_RUN_ID":              "9",
		"GITHUB_API_URL":             "https://api.github.example",
		"GITHUB_TOKEN":               "test-token",
		"RUNNER_TEMP":                runnerTemp,
		"REEVE_BIN":                  fake,
		"REEVE_INPUT_ROOT":           dir,
		"REEVE_INPUT_EXTRA_ARGS":     "",
		"REEVE_DRIFT_SCHEDULE":       "",
		"REEVE_DRIFT_PATTERN":        "",
		"REEVE_DRIFT_IF_STALE":       "false",
		"REEVE_DISPATCH_COMMAND":     step.command,
		"REEVE_DISPATCH_AUTO_ARGS":   "[]",
		"REEVE_DISPATCH_UNLOCK_REF":  "",
		"REEVE_DISPATCH_BREAK_GLASS": "false",
		"REEVE_WORKLOAD_SHA":         "",
		"REEVE_WORKLOAD_IS_PR":       "false",
		"PID_OUT":                    pidPath,
		"SIGNAL_OUT":                 signalPath,
		"ARGS_OUT":                   argsPath,
		"CURL_OUT":                   curlPath,
		"FAKE_OUTPUT":                step.output,
		"FAKE_STATUS":                strconv.Itoa(step.status),
		"FAKE_SIGNAL_STATUS":         strconv.Itoa(step.signalStatus),
	}
	if step.wait {
		env["FAKE_WAIT"] = "1"
	}
	for k, v := range step.env {
		env[k] = v
	}
	// Start from an empty environment so values from the CI runner, such as
	// GITHUB_RUN_ID, cannot change the arguments under test.
	cmdEnv := make([]string, 0, len(env)+1)
	for k, v := range env {
		cmdEnv = append(cmdEnv, k+"="+v)
	}
	if home := os.Getenv("HOME"); home != "" {
		cmdEnv = append(cmdEnv, "HOME="+home)
	}

	// #nosec G204 -- bash executes the repository-owned action script with fixed test inputs.
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = cmdEnv
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var output bytes.Buffer
	cmd.Stdout = &output
	cmd.Stderr = &output
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	var waitErr error
	done := make(chan struct{})
	go func() {
		waitErr = cmd.Wait()
		close(done)
	}()

	res := actionResult{stepPID: cmd.Process.Pid}
	if step.wait {
		deadline := time.After(10 * time.Second)
		for {
			data, err := os.ReadFile(pidPath)
			if err == nil {
				res.fakePID, err = strconv.Atoi(strings.TrimSpace(string(data)))
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			select {
			case <-done:
				t.Fatalf("action script exited before starting reeve: %v\n%s", waitErr, output.String())
			case <-deadline:
				t.Fatal("reeve never started")
			case <-time.After(20 * time.Millisecond):
			}
		}
		if err := syscall.Kill(cmd.Process.Pid, step.sig); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("action script still running\n%s", output.String())
	}

	res.output = output.String()
	res.exitCode = 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(waitErr, &exitErr) {
			t.Fatal(waitErr)
		}
		res.exitCode = exitErr.ExitCode()
	}
	res.received = strings.TrimSpace(readOptional(t, signalPath))
	if args := strings.TrimSuffix(readOptional(t, argsPath), "\n"); args != "" {
		res.args = strings.Split(args, "\n")
	}
	res.curlCalls = strings.Count(readOptional(t, curlPath), "call")
	if leftovers, err := os.ReadDir(runnerTemp); err != nil {
		t.Fatal(err)
	} else if len(leftovers) != 0 {
		t.Fatalf("step left %d files in RUNNER_TEMP", len(leftovers))
	}
	return res
}

func readOptional(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return string(data)
}
