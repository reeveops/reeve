package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"
)

// Migrator applies per-config_type version bumps. Each registered
// migration converts version N→N+1 for a single file. It also applies
// same-version rewrites: spelling modernisations (deprecated aliases) that
// do not change the schema version.
type Migrator struct {
	registry map[migrationKey]migrationFn
	rewrites map[string][]rewriteFn
}

type migrationKey struct {
	ConfigType string
	From       int
}

type migrationFn func(*yaml.Node) error

// rewriteFn modernises a file in place without a version bump. It reports
// whether it changed anything.
type rewriteFn func(*yaml.Node) (bool, error)

// NewMigrator returns a Migrator with the built-in migrations registered.
func NewMigrator() *Migrator {
	m := &Migrator{registry: map[migrationKey]migrationFn{}, rewrites: map[string][]rewriteFn{}}
	m.registry[migrationKey{ConfigType: "notifications", From: 1}] = migrateLegacySlackToChannels
	// The slack: rewrite also runs here, without a version bump, so a
	// version 2 file that still has the block is converted too.
	m.rewrites["notifications"] = []rewriteFn{rewriteSlackToChannels}
	m.rewrites["drift"] = []rewriteFn{rewriteDriftSinksToChannels}
	m.rewrites["shared"] = []rewriteFn{rewriteUnpinnedToApprovalBinding, rewriteDropApplyCommand}
	return m
}

// rewriteSlackToChannels converts a `slack:` block at any file version. It
// reports whether the file had the key.
func rewriteSlackToChannels(root *yaml.Node) (bool, error) {
	m := docMapping(root)
	if m == nil {
		return false, fmt.Errorf("notifications: expected a mapping document")
	}
	if mappingValue(m, "slack") == nil {
		return false, nil
	}
	return true, migrateLegacySlackToChannels(root)
}

// rewriteDropApplyCommand deletes shared.yaml's removed apply.command key.
// The key has no effect: apply runs the engine's own apply.
func rewriteDropApplyCommand(root *yaml.Node) (bool, error) {
	m := docMapping(root)
	if m == nil {
		return false, fmt.Errorf("shared: expected a mapping document")
	}
	apply := mappingValue(m, "apply")
	if apply == nil || apply.Kind != yaml.MappingNode {
		return false, nil
	}
	for i := 0; i+1 < len(apply.Content); i += 2 {
		if apply.Content[i].Value == "command" {
			apply.Content = append(apply.Content[:i], apply.Content[i+2:]...)
			return true, nil
		}
	}
	return false, nil
}

// rewriteUnpinnedToApprovalBinding replaces shared.yaml's retired
// allow_unpinned_comment_approvals (shipped in v0.6.0) with approval_binding
// on approvals.default and every approvals.stacks entry: true becomes
// standard and false becomes strict_sha, which matches what false did. The loader still accepts the old key
// with the same mapping. A rule that already sets approval_binding
// is left for the loader to reject rather than guessing which value wins.
func rewriteUnpinnedToApprovalBinding(root *yaml.Node) (bool, error) {
	m := docMapping(root)
	if m == nil {
		return false, fmt.Errorf("shared: expected a mapping document")
	}
	approvalsNode := mappingValue(m, "approvals")
	if approvalsNode == nil || approvalsNode.Kind != yaml.MappingNode {
		return false, nil
	}
	var rules []*yaml.Node
	if d := mappingValue(approvalsNode, "default"); d != nil && d.Kind == yaml.MappingNode {
		rules = append(rules, d)
	}
	if st := mappingValue(approvalsNode, "stacks"); st != nil && st.Kind == yaml.MappingNode {
		for i := 1; i < len(st.Content); i += 2 {
			if st.Content[i].Kind == yaml.MappingNode {
				rules = append(rules, st.Content[i])
			}
		}
	}
	changed := false
	for _, r := range rules {
		oldIdx := -1
		hasNew := false
		for i := 0; i < len(r.Content); i += 2 {
			switch r.Content[i].Value {
			case "allow_unpinned_comment_approvals":
				oldIdx = i
			case "approval_binding":
				hasNew = true
			}
		}
		if oldIdx < 0 || hasNew {
			continue
		}
		var allow bool
		if err := r.Content[oldIdx+1].Decode(&allow); err != nil {
			return false, fmt.Errorf("shared: allow_unpinned_comment_approvals: %w", err)
		}
		value := "strict_sha"
		if allow {
			value = "standard"
		}
		key := scalarNode("approval_binding")
		key.HeadComment = r.Content[oldIdx].HeadComment
		key.LineComment = r.Content[oldIdx].LineComment
		val := scalarNode(value)
		val.LineComment = r.Content[oldIdx+1].LineComment
		r.Content[oldIdx], r.Content[oldIdx+1] = key, val
		changed = true
	}
	return changed, nil
}

// mappingValue returns the value node for key in mapping m, or nil.
func mappingValue(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// rewriteDriftSinksToChannels renames drift.yaml's retired `sinks:` key
// (shipped in v0.2.0) to `channels:`. The loader still accepts `sinks:`
// and warns. A file that already
// uses `channels:` (or has neither key) is untouched; a file with both
// keys is left for the loader to reject.
func rewriteDriftSinksToChannels(root *yaml.Node) (bool, error) {
	m := docMapping(root)
	if m == nil {
		return false, fmt.Errorf("drift: expected a mapping document")
	}
	sinksIdx, channelsIdx := -1, -1
	for i := 0; i < len(m.Content); i += 2 {
		switch m.Content[i].Value {
		case "channels":
			channelsIdx = i
		case "sinks":
			sinksIdx = i
		}
	}
	if sinksIdx < 0 || channelsIdx >= 0 {
		// Nothing to rename, or channels: already present (both-keys is a
		// loader error; renaming would create a duplicate key).
		return false, nil
	}
	key := m.Content[sinksIdx]
	renamed := scalarNode("channels")
	renamed.HeadComment = key.HeadComment
	renamed.LineComment = key.LineComment
	renamed.FootComment = key.FootComment
	m.Content[sinksIdx] = renamed
	return true, nil
}

// migrateLegacySlackToChannels rewrites the legacy `slack:` block into an
// entry of the generic `channels:` list:
//
//	slack:                      channels:
//	  enabled: true               - type: slack
//	  channel: "#x"        →        enabled: true
//	  events: [plan]                channel: "#x"
//	                                on: [plan]
//
// All other keys (auth_token, trigger, icons, rules) carry over verbatim;
// `events` is renamed to `on`. Value nodes are reused so comments and
// styles survive. A file without a `slack:` block only gets its version
// bumped. The loader calls this same function on the parsed tree, so a
// loaded `slack:` block and a migrated file give the same channel.
func migrateLegacySlackToChannels(root *yaml.Node) error {
	m := docMapping(root)
	if m == nil {
		return fmt.Errorf("notifications: expected a mapping document")
	}
	slackIdx := -1
	channelsIdx := -1
	for i := 0; i < len(m.Content); i += 2 {
		switch m.Content[i].Value {
		case "slack":
			slackIdx = i
		case "channels":
			channelsIdx = i
		}
	}
	if slackIdx < 0 {
		return nil // nothing to rewrite; version bump only
	}
	slackVal := m.Content[slackIdx+1]
	if isNullNode(slackVal) {
		// An empty `slack:` declares no channel. Drop the key.
		m.Content = append(m.Content[:slackIdx], m.Content[slackIdx+2:]...)
		return nil
	}
	if slackVal.Kind != yaml.MappingNode {
		return fmt.Errorf("notifications: slack: expected a mapping")
	}

	channel := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	channel.Content = append(channel.Content, scalarNode("type"), scalarNode("slack"))
	for i := 0; i < len(slackVal.Content); i += 2 {
		k, v := slackVal.Content[i], slackVal.Content[i+1]
		if k.Value == "events" {
			k = scalarNode("on")
			k.HeadComment = slackVal.Content[i].HeadComment
			k.LineComment = slackVal.Content[i].LineComment
		}
		channel.Content = append(channel.Content, k, v)
	}

	if channelsIdx >= 0 {
		// A channels list already exists (mixed legacy file): append the converted
		// slack entry and drop the slack key.
		seq := m.Content[channelsIdx+1]
		if seq.Kind != yaml.SequenceNode {
			return fmt.Errorf("notifications: channels: expected a sequence")
		}
		seq.Content = append(seq.Content, channel)
		m.Content = append(m.Content[:slackIdx], m.Content[slackIdx+2:]...)
		return nil
	}

	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{channel}}
	m.Content[slackIdx] = scalarNode("channels")
	m.Content[slackIdx].HeadComment = slackVal.HeadComment
	m.Content[slackIdx+1] = seq
	return nil
}

// docMapping unwraps a document node to its top-level mapping.
func docMapping(root *yaml.Node) *yaml.Node {
	n := root
	if n.Kind == yaml.DocumentNode && len(n.Content) > 0 {
		n = n.Content[0]
	}
	if n.Kind != yaml.MappingNode {
		return nil
	}
	return n
}

func scalarNode(v string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v}
}

// MigrateDirectory walks .reeve/ and migrates each file to the latest
// supported version. dryRun=true skips writes; diffs are printed.
func (m *Migrator) MigrateDirectory(dir string, dryRun bool) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// Scoped to dir: these files come from the checked-out tree, where an
	// entry can be a symlink pointing outside it. Rewriting a config in
	// place must not follow one out.
	dirRoot, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer dirRoot.Close()

	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		n := e.Name()
		if !strings.HasSuffix(n, ".yaml") && !strings.HasSuffix(n, ".yml") {
			continue
		}
		path := filepath.Join(dir, n) // for messages only
		if err := m.migrateOne(dirRoot, n, path, dryRun); err != nil {
			return fmt.Errorf("%s: %w", n, err)
		}
	}
	return nil
}

// migrateOne migrates the file named name inside dirRoot. path is the same
// file's display path, used only in messages.
func (m *Migrator) migrateOne(dirRoot *os.Root, name, path string, dryRun bool) error {
	data, err := dirRoot.ReadFile(name)
	if err != nil {
		return err
	}
	// Extract header without strict unmarshal so old files still parse.
	// Match the two keys independently so any order and interleaved comments
	// or blank lines are tolerated (the loader accepts them, so migrate must
	// too).
	vm := versionRE.FindSubmatch(data)
	ctm := configTypeRE.FindSubmatch(data)
	if vm == nil || ctm == nil {
		return fmt.Errorf("cannot find version + config_type header")
	}
	fromVer := 0
	if _, err := fmt.Sscanf(string(vm[1]), "%d", &fromVer); err != nil {
		return err
	}
	configType := string(ctm[1])

	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return err
	}

	changed := false
	cur := fromVer
	for {
		fn, ok := m.registry[migrationKey{ConfigType: configType, From: cur}]
		if !ok {
			break
		}
		if err := fn(&root); err != nil {
			return err
		}
		if err := setScalarField(&root, "version", fmt.Sprintf("%d", cur+1)); err != nil {
			return err
		}
		cur++
		changed = true
	}

	for _, rw := range m.rewrites[configType] {
		did, err := rw(&root)
		if err != nil {
			return err
		}
		changed = changed || did
	}

	if !changed {
		return nil
	}
	out, err := yaml.Marshal(&root)
	if err != nil {
		return err
	}
	if dryRun {
		fmt.Printf("--- would migrate %s (v%d → v%d) ---\n%s\n", path, fromVer, cur, string(out))
		return nil
	}
	if err := dirRoot.WriteFile(name+".bak", data, 0o600); err != nil {
		return fmt.Errorf("backup: %w", err)
	}
	return dirRoot.WriteFile(name, out, 0o600)
}

// Header matchers tolerate what the strict loader accepts: optional quotes
// around the value and a trailing line comment. Without this, a valid header
// like `version: 1  # schema` or `config_type: "drift"` failed the migrator
// (which then aborted the whole directory), so files the loader was happy to
// read could not be migrated.
var (
	versionRE    = regexp.MustCompile(`(?m)^version:\s*["']?(\d+)["']?\s*(?:#.*)?$`)
	configTypeRE = regexp.MustCompile(`(?m)^config_type:\s*["']?([a-z_]+)["']?\s*(?:#.*)?$`)
)

func setScalarField(root *yaml.Node, key, value string) error {
	if root.Kind == yaml.DocumentNode && len(root.Content) > 0 {
		return setScalarField(root.Content[0], key, value)
	}
	if root.Kind != yaml.MappingNode {
		return fmt.Errorf("expected mapping, got %v", root.Kind)
	}
	for i := 0; i < len(root.Content); i += 2 {
		if root.Content[i].Value == key {
			root.Content[i+1].Value = value
			return nil
		}
	}
	root.Content = append(root.Content,
		&yaml.Node{Kind: yaml.ScalarNode, Value: key},
		&yaml.Node{Kind: yaml.ScalarNode, Value: value},
	)
	return nil
}
