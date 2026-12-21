package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// RetiredKind says how a released config key changed.
type RetiredKind string

const (
	// RetiredRenamed is a key with a new name and the same shape, or a
	// scalar with a fixed value mapping.
	RetiredRenamed RetiredKind = "renamed"
	// RetiredRestructured is a key whose replacement has a different shape.
	// The old key keeps its old behavior and does not gain the new options.
	RetiredRestructured RetiredKind = "restructured"
	// RetiredRemoved is a key with no replacement. It loads and has no
	// effect.
	RetiredRemoved RetiredKind = "removed"
)

// RetiredRemovalRelease is the release in which retired keys stop loading.
const RetiredRemovalRelease = "reeve 2.0"

// retiredDocsBase is the page every retired-key message links to.
const retiredDocsBase = "https://github.com/reeveops/reeve/blob/master/docs/configuration.md#"

// ErrRetiredKeyConflict reports a file that sets a retired key and its
// replacement in the same place. reeve does not pick one of the two values.
var ErrRetiredKeyConflict = errors.New("retired key and its replacement both set")

// RetiredKey is one entry in the retired-key table. The loader, `reeve lint`
// and `reeve migrate-config` all take retired-key behavior from the table.
type RetiredKey struct {
	// ConfigType is the config_type of the file that holds the key.
	ConfigType string
	// Path is the dotted key path. A `*` segment matches any map key.
	Path string
	Kind RetiredKind
	// Replacement is the new key or form. Empty for a removed key.
	Replacement string
	// Note is one sentence for a removed key: what reeve does instead.
	Note string
	// Anchor is the heading anchor in docs/configuration.md.
	Anchor string
	// Migrates reports that `reeve migrate-config` rewrites the key.
	Migrates bool

	// conflictsWith is a sibling key that cannot be set next to this one.
	conflictsWith string
	// load changes the parsed tree so the strict decoder accepts the old
	// key. Nil when a schema field already accepts it.
	load func(root *yaml.Node) error
}

// retiredKeys is the table. A change that renames, restructures or removes a
// released config key adds its entry here in the same change.
var retiredKeys = []RetiredKey{
	{
		ConfigType:  "shared",
		Path:        "approvals.default.allow_unpinned_comment_approvals",
		Kind:        RetiredRenamed,
		Replacement: "approval_binding",
		Anchor:      "retired-keys",
		Migrates:    true,
	},
	{
		ConfigType:  "shared",
		Path:        "approvals.stacks.*.allow_unpinned_comment_approvals",
		Kind:        RetiredRenamed,
		Replacement: "approval_binding",
		Anchor:      "retired-keys",
		Migrates:    true,
	},
	{
		ConfigType:    "drift",
		Path:          "sinks",
		Kind:          RetiredRenamed,
		Replacement:   "channels",
		Anchor:        "retired-keys",
		Migrates:      true,
		conflictsWith: "channels",
	},
	{
		ConfigType:    "notifications",
		Path:          "slack",
		Kind:          RetiredRestructured,
		Replacement:   "the channels list",
		Anchor:        "retired-keys",
		Migrates:      true,
		conflictsWith: "channels",
		load:          migrateLegacySlackToChannels,
	},
	{
		ConfigType: "shared",
		Path:       "apply.command",
		Kind:       RetiredRemoved,
		Note:       "reeve runs the engine's own apply.",
		Anchor:     "retired-keys",
		Migrates:   true,
		load: func(root *yaml.Node) error {
			_, err := rewriteDropApplyCommand(root)
			return err
		},
	},
}

// RetiredKeys returns a copy of the retired-key table.
func RetiredKeys() []RetiredKey {
	return append([]RetiredKey(nil), retiredKeys...)
}

// RetiredFinding is one retired key found in one config file.
type RetiredFinding struct {
	Key RetiredKey
	// File is the repo-relative config file, for example .reeve/drift.yaml.
	File string
	// Path is the concrete key path, with any `*` resolved.
	Path string
	Line int

	// conflict is set when the replacement key sits next to the old key.
	conflict bool
}

// DocsURL is the page that explains the update path for the key.
func (f RetiredFinding) DocsURL() string { return retiredDocsBase + f.Key.Anchor }

// Warning is the one-line message logged at load. It holds key names only,
// never a config value.
func (f RetiredFinding) Warning() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s:%d: ", f.File, f.Line)
	switch f.Key.Kind {
	case RetiredRemoved:
		fmt.Fprintf(&b, "%s was removed and has no effect. ", f.Path)
		if f.Key.Note != "" {
			b.WriteString(f.Key.Note + " ")
		}
		fmt.Fprintf(&b, "Delete the key. It stops loading in %s.", RetiredRemovalRelease)
	case RetiredRestructured:
		fmt.Fprintf(&b, "%s is deprecated and is removed in %s. It keeps its old behavior. New options need %s.",
			f.Path, RetiredRemovalRelease, f.Key.Replacement)
	default:
		fmt.Fprintf(&b, "%s is deprecated and is removed in %s. Use %s.",
			f.Path, RetiredRemovalRelease, f.Key.Replacement)
	}
	if f.Key.Migrates {
		b.WriteString(" Run `reeve migrate-config`, or see ")
	} else {
		b.WriteString(" See ")
	}
	b.WriteString(f.DocsURL())
	return b.String()
}

// FormatRetiredReport renders the `reeve lint` block for each finding. It
// returns "" when there are no findings.
func FormatRetiredReport(findings []RetiredFinding) string {
	var b strings.Builder
	for _, f := range findings {
		state := "removed in " + RetiredRemovalRelease
		if f.Key.Kind == RetiredRemoved {
			state = "has no effect, stops loading in " + RetiredRemovalRelease
		}
		fmt.Fprintf(&b, "%s:%d  %s  (%s, %s)\n", f.File, f.Line, f.Path, f.Key.Kind, state)
		if f.Key.Kind == RetiredRemoved {
			b.WriteString("  use:  nothing, delete the key\n")
		} else {
			fmt.Fprintf(&b, "  use:  %s\n", f.Key.Replacement)
		}
		if f.Key.Migrates {
			b.WriteString("  fix:  reeve migrate-config\n")
		}
		fmt.Fprintf(&b, "  docs: %s\n", f.DocsURL())
	}
	return b.String()
}

// scanRetired returns every retired key in one parsed config file, in file
// order. file is the display path.
func scanRetired(configType, file string, root *yaml.Node) []RetiredFinding {
	top := docMapping(root)
	if top == nil {
		return nil
	}
	var out []RetiredFinding
	for _, key := range retiredKeys {
		if key.ConfigType != configType {
			continue
		}
		segs := strings.Split(key.Path, ".")
		walkRetired(top, segs, nil, func(parent, keyNode, value *yaml.Node, path []string) {
			// An old key with an empty value sets nothing. The schema
			// field decodes it to its zero value, as it always did. A
			// removed key has no field, so it is still reported and dropped.
			if key.Kind != RetiredRemoved && isNullNode(value) {
				return
			}
			f := RetiredFinding{Key: key, File: file, Path: strings.Join(path, "."), Line: keyNode.Line}
			if key.conflictsWith != "" && mappingValue(parent, key.conflictsWith) != nil {
				f.conflict = true
			}
			out = append(out, f)
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// walkRetired calls found for each key node that matches segs under m.
func walkRetired(m *yaml.Node, segs, prefix []string, found func(parent, keyNode, value *yaml.Node, path []string)) {
	if m == nil || m.Kind != yaml.MappingNode || len(segs) == 0 {
		return
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		k, v := m.Content[i], m.Content[i+1]
		if segs[0] != "*" && segs[0] != k.Value {
			continue
		}
		path := append(append([]string(nil), prefix...), k.Value)
		if len(segs) == 1 {
			found(m, k, v, path)
			continue
		}
		walkRetired(v, segs[1:], path, found)
	}
}

// isNullNode reports a YAML null: `key:`, `key: null` or `key: ~`.
func isNullNode(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!null"
}

// applyRetired scans one file and prepares it for the strict decode. It
// returns the findings and the bytes to decode: data itself when no retired
// key needs a tree change. A retired key next to its replacement is an
// ErrRetiredKeyConflict. No retired key of any kind fails the load.
func applyRetired(configType, file string, data []byte) ([]RetiredFinding, []byte, error) {
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		// The strict decode reports the parse error with its own context.
		return nil, data, nil
	}
	findings := scanRetired(configType, file, &root)
	changed := false
	for _, f := range findings {
		if f.conflict {
			return nil, nil, fmt.Errorf("%s:%d: %w: %s and %s; keep %s and delete %s. See %s",
				f.File, f.Line, ErrRetiredKeyConflict, f.Path, f.Key.conflictsWith, f.Key.conflictsWith, f.Path, f.DocsURL())
		}
		if f.Key.load == nil {
			continue
		}
		if err := f.Key.load(&root); err != nil {
			return nil, nil, fmt.Errorf("%s: %w", file, err)
		}
		changed = true
	}
	if !changed {
		return findings, data, nil
	}
	// The tree holds the first document only. Keep the loader's refusal of
	// a second document, which re-encoding the tree would hide.
	if err := rejectSecondDocument(data); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	out, err := yaml.Marshal(&root)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", file, err)
	}
	return findings, out, nil
}

// rejectSecondDocument fails when data holds more than one YAML document.
func rejectSecondDocument(data []byte) error {
	dec := yaml.NewDecoder(bytesReader(data))
	var first, extra any
	if err := dec.Decode(&first); err != nil {
		return nil
	}
	if err := dec.Decode(&extra); err == nil {
		return errors.New("multiple YAML documents in one file are not supported (found a second document)")
	}
	return nil
}

// ScanRetiredDir lists every retired key in root's .reeve directory without
// loading the config, so `reeve lint` can report them all in one run. A file
// that does not parse is skipped. The load reports it.
func ScanRetiredDir(root string) ([]RetiredFinding, error) {
	dir := filepath.Join(root, ".reeve")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	// Scoped to .reeve/: an entry can be a symlink that points out of the
	// checked-out tree.
	dirRoot, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer dirRoot.Close()

	var out []RetiredFinding
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() || (!strings.HasSuffix(n, ".yaml") && !strings.HasSuffix(n, ".yml")) {
			continue
		}
		data, err := dirRoot.ReadFile(n)
		if err != nil {
			continue
		}
		var hdr struct {
			ConfigType string `yaml:"config_type"`
		}
		if err := yaml.Unmarshal(data, &hdr); err != nil || hdr.ConfigType == "" {
			continue
		}
		var node yaml.Node
		if err := yaml.Unmarshal(data, &node); err != nil {
			continue
		}
		out = append(out, scanRetired(hdr.ConfigType, repoRelConfigPath(n), &node)...)
	}
	return out, nil
}
