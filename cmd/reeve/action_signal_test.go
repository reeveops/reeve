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

const fakeSignalReeve = `#!/bin/sh
trap 'echo INT > "$SIGNAL_OUT"; exit 130' INT
trap 'echo TERM > "$SIGNAL_OUT"; exit 143' TERM
echo $$ > "$PID_OUT.tmp"
mv "$PID_OUT.tmp" "$PID_OUT"
while :; do sleep 0.05; done
`

func TestActionForwardsCancelSignals(t *testing.T) {
	t.Parallel()
	script := extractRunReeveScript(t, readRepoFile(t, ".github", "actions", "reeve", "action.yml"))
	tests := []struct {
		name      string
		command   string
		eventName string
		eventJSON string
		wantExec  bool
	}{
		{name: "preview on pull_request", command: "preview", eventName: "pull_request", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true},
		{name: "preview on issue_comment", command: "run preview", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true},
		{name: "local preview", command: "preview", eventName: "workflow_dispatch", eventJSON: `{}`, wantExec: true},
		{name: "approved", command: "approved", eventName: "pull_request_review", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true},
		{name: "ready", command: "ready", eventName: "pull_request", eventJSON: `{"pull_request":{"number":7}}`, wantExec: true},
		{name: "apply", command: "apply", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true},
		{name: "refresh", command: "refresh", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true},
		{name: "pr-help", command: "pr-help", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true},
		{name: "explain", command: "run explain", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: true},
		{name: "drift", command: "drift run", eventName: "schedule", eventJSON: `{}`, wantExec: true},
		{name: "unlock", command: "unlock", eventName: "issue_comment", eventJSON: `{"issue":{"number":7}}`, wantExec: false},
	}
	for _, tt := range tests {
		for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM} {
			t.Run(tt.name+"/"+sig.String(), func(t *testing.T) {
				t.Parallel()
				stepPID, fakePID, received := runActionUntilSignal(t, script, tt.command, tt.eventName, tt.eventJSON, sig)
				if tt.wantExec && fakePID != stepPID {
					t.Fatalf("reeve pid %d is not the step shell pid %d: the step must exec reeve", fakePID, stepPID)
				}
				if received == "" {
					t.Fatalf("%s sent to the step shell never reached reeve", sig)
				}
			})
		}
	}
}

func runActionUntilSignal(t *testing.T, script, command, eventName, eventJSON string, sig syscall.Signal) (stepPID, fakePID int, received string) {
	t.Helper()
	dir := t.TempDir()
	eventPath := filepath.Join(dir, "event.json")
	pidPath := filepath.Join(dir, "reeve.pid")
	signalPath := filepath.Join(dir, "signal")
	fake := filepath.Join(dir, "reeve")
	if err := os.WriteFile(eventPath, []byte(eventJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fake, []byte(fakeSignalReeve), 0o700); err != nil {
		t.Fatal(err)
	}

	// #nosec G204 -- bash executes the repository-owned action script with fixed test inputs.
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(),
		"GITHUB_WORKSPACE="+dir,
		"GITHUB_EVENT_NAME="+eventName,
		"GITHUB_EVENT_PATH="+eventPath,
		"REEVE_BIN="+fake,
		"REEVE_INPUT_ROOT="+dir,
		"REEVE_INPUT_EXTRA_ARGS=",
		"REEVE_DRIFT_SCHEDULE=",
		"REEVE_DRIFT_PATTERN=",
		"REEVE_DRIFT_IF_STALE=false",
		"REEVE_DISPATCH_COMMAND="+command,
		"REEVE_DISPATCH_AUTO_ARGS=[]",
		"REEVE_DISPATCH_UNLOCK_REF=",
		"REEVE_DISPATCH_BREAK_GLASS=false",
		"REEVE_WORKLOAD_SHA=",
		"REEVE_WORKLOAD_IS_PR=false",
		"PID_OUT="+pidPath,
		"SIGNAL_OUT="+signalPath,
	)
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

	deadline := time.After(10 * time.Second)
	for {
		data, err := os.ReadFile(pidPath)
		if err == nil {
			fakePID, err = strconv.Atoi(strings.TrimSpace(string(data)))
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

	if err := syscall.Kill(cmd.Process.Pid, sig); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("action script still running after %s", sig)
	}
	data, err := os.ReadFile(signalPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return cmd.Process.Pid, fakePID, strings.TrimSpace(string(data))
}
