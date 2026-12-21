package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// retiredFixtures holds one config file per table entry that uses the key.
var retiredFixtures = map[string]struct {
	file string
	body string
}{
	"shared/approvals.default.allow_unpinned_comment_approvals": {"shared.yaml", `version: 1
config_type: shared
bucket: {type: filesystem, name: x}
approvals:
  default:
    allow_unpinned_comment_approvals: false
`},
	"shared/approvals.stacks.*.allow_unpinned_comment_approvals": {"shared.yaml", `version: 1
config_type: shared
bucket: {type: filesystem, name: x}
approvals:
  stacks:
    "*/prod":
      allow_unpinned_comment_approvals: true
`},
	"drift/sinks": {"drift.yaml", `version: 1
config_type: drift
sinks:
  - type: slack
    channel: "#drift"
    on: [drift_detected]
`},
	"notifications/slack": {"notifications.yaml", legacyNotifications},
	"shared/apply.command": {"shared.yaml", `version: 1
config_type: shared
bucket: {type: filesystem, name: x}
apply:
  trigger: comment
  command: "/reeve apply"
`},
}

func loadRetiredFixture(t *testing.T, file, body string) *Config {
	t.Helper()
	files := map[string]string{"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin}
	files[file] = body
	cfg, err := Load(writeReeve(t, files))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return cfg
}

// Every table entry loads, warns once, and names the removal release and the
// docs link. None carries a config value.
func TestRetiredKeysLoadAndWarn(t *testing.T) {
	t.Parallel()
	for _, key := range RetiredKeys() {
		id := key.ConfigType + "/" + key.Path
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fx, ok := retiredFixtures[id]
			if !ok {
				t.Fatalf("no fixture for table entry %s", id)
			}
			cfg := loadRetiredFixture(t, fx.file, fx.body)
			if len(cfg.Retired) != 1 {
				t.Fatalf("findings = %d, want 1: %+v", len(cfg.Retired), cfg.Retired)
			}
			f := cfg.Retired[0]
			if f.Key.Path != key.Path || f.Key.Kind != key.Kind {
				t.Fatalf("finding = %+v, want entry %s", f, id)
			}
			if f.File != ".reeve/"+fx.file || f.Line == 0 {
				t.Fatalf("file/line = %s:%d", f.File, f.Line)
			}
			w := f.Warning()
			for _, want := range []string{RetiredRemovalRelease, retiredDocsBase + key.Anchor, "migrate-config"} {
				if !strings.Contains(w, want) {
					t.Errorf("warning %q lacks %q", w, want)
				}
			}
			for _, secret := range []string{"xoxb-test", "#infra-deploys", "/reeve apply"} {
				if strings.Contains(w, secret) {
					t.Errorf("warning %q carries config value %q", w, secret)
				}
			}
			if got := cfg.DeprecationWarnings(); len(got) != 1 || got[0] != w {
				t.Errorf("DeprecationWarnings = %v", got)
			}
		})
	}
}

func TestRetiredKeysKeepOldBehavior(t *testing.T) {
	t.Parallel()

	t.Run("sinks become the channels", func(t *testing.T) {
		t.Parallel()
		fx := retiredFixtures["drift/sinks"]
		cfg := loadRetiredFixture(t, fx.file, fx.body)
		if len(cfg.Drift.Channels) != 1 || cfg.Drift.Channels[0].Channel != "#drift" {
			t.Fatalf("channels = %+v", cfg.Drift.Channels)
		}
	})

	t.Run("unpinned false is strict_sha", func(t *testing.T) {
		t.Parallel()
		fx := retiredFixtures["shared/approvals.default.allow_unpinned_comment_approvals"]
		cfg := loadRetiredFixture(t, fx.file, fx.body)
		if got := cfg.Shared.Approvals.Default.ResolvedApprovalBinding(); got != "strict_sha" {
			t.Fatalf("binding = %q, want strict_sha", got)
		}
	})

	t.Run("apply.command is ignored", func(t *testing.T) {
		t.Parallel()
		fx := retiredFixtures["shared/apply.command"]
		cfg := loadRetiredFixture(t, fx.file, fx.body)
		if got := string(cfg.Shared.Apply.TriggerMode()); got != "comment" {
			t.Fatalf("trigger = %q, the rest of apply: must still load", got)
		}
		if w := cfg.Retired[0].Warning(); !strings.Contains(w, "has no effect") || !strings.Contains(w, "Delete the key") {
			t.Fatalf("warning = %q", w)
		}
	})

	// The loaded slack: block and the migrated file give the same channel.
	t.Run("slack block equals its migration", func(t *testing.T) {
		t.Parallel()
		loaded := loadRetiredFixture(t, "notifications.yaml", legacyNotifications)

		root := writeReeve(t, map[string]string{
			"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin,
			"notifications.yaml": legacyNotifications,
		})
		if err := NewMigrator().MigrateDirectory(filepath.Join(root, ".reeve"), false); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		migrated, err := Load(root)
		if err != nil {
			t.Fatalf("Load migrated: %v", err)
		}
		a, _ := yaml.Marshal(loaded.Notifications.Channels)
		b, _ := yaml.Marshal(migrated.Notifications.Channels)
		if string(a) != string(b) {
			t.Fatalf("loaded:\n%s\nmigrated:\n%s", a, b)
		}
		if len(migrated.Retired) != 0 {
			t.Fatalf("migrated config still has retired keys: %+v", migrated.Retired)
		}
	})
}

func TestRetiredKeyWarnsOncePerPath(t *testing.T) {
	t.Parallel()
	cfg := loadRetiredFixture(t, "shared.yaml", `version: 1
config_type: shared
bucket: {type: filesystem, name: x}
approvals:
  default:
    allow_unpinned_comment_approvals: true
  stacks:
    "*/prod":
      allow_unpinned_comment_approvals: false
apply:
  command: "/reeve apply"
`)
	var paths []string
	for _, f := range cfg.Retired {
		paths = append(paths, f.Path)
	}
	want := "approvals.default.allow_unpinned_comment_approvals|approvals.stacks.*/prod.allow_unpinned_comment_approvals|apply.command"
	if got := strings.Join(paths, "|"); got != want {
		t.Fatalf("paths = %s\nwant    %s", got, want)
	}
}

func TestRetiredKeyWithReplacementFails(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ file, body string }{
		"sinks and channels": {"drift.yaml", `version: 1
config_type: drift
channels: []
sinks:
  - type: slack
    channel: "#drift"
    on: [drift_detected]
`},
		"slack and channels": {"notifications.yaml", legacyNotifications + `channels:
  - type: slack
    channel: "#other"
`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Load(writeReeve(t, map[string]string{
				"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin, tc.file: tc.body,
			}))
			if !errors.Is(err, ErrRetiredKeyConflict) {
				t.Fatalf("want ErrRetiredKeyConflict, got %v", err)
			}
		})
	}
}

// A version 2 notifications file that still has a slack: block loads, and
// migrate-config converts it.
func TestRetiredSlackBlockInVersion2File(t *testing.T) {
	t.Parallel()
	v2 := strings.Replace(legacyNotifications, "version: 1", "version: 2", 1)
	root := writeReeve(t, map[string]string{
		"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin, "notifications.yaml": v2,
	})
	cfg, err := Load(root)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Notifications.Channels) != 1 || len(cfg.Retired) != 1 {
		t.Fatalf("channels = %+v, retired = %+v", cfg.Notifications.Channels, cfg.Retired)
	}
	if err := NewMigrator().MigrateDirectory(filepath.Join(root, ".reeve"), false); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	found, err := ScanRetiredDir(root)
	if err != nil || len(found) != 0 {
		t.Fatalf("after migrate: findings = %+v, err = %v", found, err)
	}
	after, err := Load(root)
	if err != nil || len(after.Notifications.Channels) != 1 {
		t.Fatalf("migrated v2 file: %v, %+v", err, after)
	}
}

// An old key with an empty value sets nothing, as before. It is not a
// finding and not a conflict, and migrate-config accepts the file.
func TestRetiredKeyWithNullValue(t *testing.T) {
	t.Parallel()
	cases := map[string]struct{ file, body string }{
		"slack null":              {"notifications.yaml", "version: 1\nconfig_type: notifications\nslack: null\n"},
		"slack empty":             {"notifications.yaml", "version: 2\nconfig_type: notifications\nslack:\n"},
		"slack null and channels": {"notifications.yaml", "version: 2\nconfig_type: notifications\nslack: ~\nchannels:\n  - type: slack\n    channel: \"#x\"\n"},
		"sinks null and channels": {"drift.yaml", "version: 1\nconfig_type: drift\nsinks:\nchannels: []\n"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := writeReeve(t, map[string]string{
				"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin, tc.file: tc.body,
			})
			cfg, err := Load(root)
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if len(cfg.Retired) != 0 {
				t.Fatalf("retired = %+v, want none", cfg.Retired)
			}
			if err := NewMigrator().MigrateDirectory(filepath.Join(root, ".reeve"), true); err != nil {
				t.Fatalf("migrate --dry-run: %v", err)
			}
		})
	}
}

// The conflict error must not send the user to migrate-config, which leaves
// a file with both keys as it is.
func TestRetiredConflictErrorDoesNotNameMigrate(t *testing.T) {
	t.Parallel()
	_, err := Load(writeReeve(t, map[string]string{
		"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin,
		"drift.yaml": "version: 1\nconfig_type: drift\nchannels: []\nsinks:\n  - type: slack\n    channel: \"#d\"\n    on: [drift_detected]\n",
	}))
	if !errors.Is(err, ErrRetiredKeyConflict) {
		t.Fatalf("want ErrRetiredKeyConflict, got %v", err)
	}
	if strings.Contains(err.Error(), "migrate-config") {
		t.Fatalf("conflict error names migrate-config: %v", err)
	}
	if !strings.Contains(err.Error(), ".reeve/drift.yaml") {
		t.Fatalf("conflict error lacks the file: %v", err)
	}
}

// A retired key must not hide the loader's refusal of a second document.
func TestRetiredKeyKeepsSecondDocumentRefusal(t *testing.T) {
	t.Parallel()
	_, err := Load(writeReeve(t, map[string]string{
		"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin,
		"notifications.yaml": legacyNotifications + "---\nchannels: []\n",
	}))
	if err == nil || !strings.Contains(err.Error(), "multiple YAML documents") {
		t.Fatalf("want second-document refusal, got %v", err)
	}
	if !strings.Contains(err.Error(), ".reeve/notifications.yaml") {
		t.Fatalf("refusal lacks the file name: %v", err)
	}
}

// The table test: every entry is rewritable, its rewrite clears the key, the
// result still loads, and the docs have a row for it.
func TestRetiredTableIsComplete(t *testing.T) {
	t.Parallel()
	docs, err := os.ReadFile(filepath.Join("..", "..", "docs", "configuration.md"))
	if err != nil {
		t.Fatal(err)
	}
	section := string(docs)
	i := strings.Index(section, "\n## Retired keys\n")
	if i < 0 {
		t.Fatal("docs/configuration.md has no \"Retired keys\" section")
	}
	section = section[i:]
	if j := strings.Index(section[1:], "\n## "); j >= 0 {
		section = section[:j+1]
	}

	for _, key := range RetiredKeys() {
		id := key.ConfigType + "/" + key.Path
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			if key.Anchor != "retired-keys" {
				t.Errorf("anchor %q has no section in docs/configuration.md", key.Anchor)
			}
			leaf := key.Path[strings.LastIndex(key.Path, ".")+1:]
			if key.Kind == RetiredRemoved {
				leaf = key.Path
			}
			if !strings.Contains(section, "`"+leaf+"`") {
				t.Errorf("docs \"Retired keys\" table has no row for `%s`", leaf)
			}
			if !key.Migrates {
				t.Fatalf("entry is not marked rewritable")
			}
			fx, ok := retiredFixtures[id]
			if !ok {
				t.Fatalf("no fixture for table entry %s", id)
			}
			files := map[string]string{"shared.yaml": sharedYAMLMin, "pulumi.yaml": engineYAMLMin}
			files[fx.file] = fx.body
			root := writeReeve(t, files)
			if err := NewMigrator().MigrateDirectory(filepath.Join(root, ".reeve"), false); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			found, err := ScanRetiredDir(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(found) != 0 {
				t.Fatalf("migrate-config left retired keys: %+v", found)
			}
			if _, err := Load(root); err != nil {
				t.Fatalf("migrated config does not load: %v", err)
			}
		})
	}
}

func TestScanRetiredDirAndReport(t *testing.T) {
	t.Parallel()
	root := writeReeve(t, map[string]string{
		"shared.yaml": retiredFixtures["shared/apply.command"].body,
		"pulumi.yaml": engineYAMLMin,
		"drift.yaml":  retiredFixtures["drift/sinks"].body,
		"broken.yaml": "version: 1\nconfig_type: drift\n  bad: [",
	})
	found, err := ScanRetiredDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 2 {
		t.Fatalf("findings = %+v, want sinks and apply.command", found)
	}
	got := FormatRetiredReport(found)
	want := `.reeve/drift.yaml:3  sinks  (renamed, removed in reeve 2.0)
  use:  channels
  fix:  reeve migrate-config
  docs: https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
.reeve/shared.yaml:6  apply.command  (removed, has no effect, stops loading in reeve 2.0)
  use:  nothing, delete the key
  fix:  reeve migrate-config
  docs: https://github.com/reeveops/reeve/blob/master/docs/configuration.md#retired-keys
`
	if got != want {
		t.Fatalf("report:\n%s\nwant:\n%s", got, want)
	}
	if FormatRetiredReport(nil) != "" {
		t.Fatal("no findings must print nothing")
	}
}
