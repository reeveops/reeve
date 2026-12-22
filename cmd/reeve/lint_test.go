package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// lintRepo lays out a repo whose config uses retired keys and chdirs into
// it. The terraform engine finds no modules, so lint needs no engine binary.
func lintRepo(t *testing.T, files map[string]string) {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".reeve"), 0o750); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{
		"shared.yaml": `version: 1
config_type: shared
bucket: {type: filesystem, name: ./.reeve-state}
preconditions:
  require_checks_passing: true
  require_up_to_date: true
`,
		"terraform.yaml": "version: 1\nconfig_type: engine\nengine:\n  type: terraform\n",
	}
	for name, body := range files {
		base[name] = body
	}
	for name, body := range base {
		mustWrite(t, filepath.Join(root, ".reeve", name), body)
	}
	t.Chdir(root)
}

// captureSlog routes the default logger into a buffer for the test.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

func TestLintReportsRetiredKeysOnceAndExitsZero(t *testing.T) {
	lintRepo(t, map[string]string{
		"drift.yaml": "version: 1\nconfig_type: drift\nsinks:\n  - type: slack\n    channel: \"#drift\"\n    on: [drift_detected]\n",
		"shared.yaml": `version: 1
config_type: shared
bucket: {type: filesystem, name: ./.reeve-state}
preconditions:
  require_checks_passing: true
  require_up_to_date: true
apply:
  command: "/reeve apply"
`,
	})
	logs := captureSlog(t)

	out, err := runReeve(t, "lint")
	if err != nil {
		t.Fatalf("lint must exit 0 on retired keys: %v\n%s", err, out)
	}
	for _, want := range []string{
		".reeve/drift.yaml:3  sinks  (renamed, removed in reeve 2.0)",
		"  use:  channels",
		".reeve/shared.yaml:8  apply.command  (removed, has no effect, stops loading in reeve 2.0)",
		"  fix:  reeve migrate-config",
		"docs/configuration.md#retired-keys",
		"OK - 1 engine config(s) loaded",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("lint output lacks %q:\n%s", want, out)
		}
	}
	if n := strings.Count(out, "sinks  (renamed"); n != 1 {
		t.Errorf("sinks reported %d times, want 1:\n%s", n, out)
	}
	// The load must not log the same keys again.
	if strings.Contains(logs.String(), "is deprecated") || strings.Contains(logs.String(), "has no effect") {
		t.Errorf("lint logged retired keys a second time:\n%s", logs.String())
	}
}

func TestLintPrintsNoRetiredReportForCurrentConfig(t *testing.T) {
	lintRepo(t, nil)
	out, err := runReeve(t, "lint")
	if err != nil {
		t.Fatalf("lint: %v\n%s", err, out)
	}
	if strings.Contains(out, "retired-keys") {
		t.Errorf("current config must print no retired-key report:\n%s", out)
	}
}
