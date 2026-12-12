package config

import (
	"errors"
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/config/schemas"
	"gopkg.in/yaml.v3"
)

func TestBreakGlassJustificationConfig(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		block      string // YAML under break_glass.justification ("" = key absent)
		wantErr    error
		wantAnyErr bool // an error with no sentinel (strict unknown key)
		wantMin    *int
		wantDef    bool
		wantPhrase []string
	}{
		{name: "absent keeps defaults"},
		{name: "min_length parses", block: "min_length: 20", wantMin: ptr(20)},
		{name: "min_length 0 is allowed", block: "min_length: 0", wantMin: ptr(0)},
		{name: "negative min_length is rejected", block: "min_length: -1", wantErr: ErrInvalidBreakGlassJustification},
		{name: "banned default", block: "banned: default", wantDef: true},
		{name: "banned list", block: `banned: ["see ticket", "n/a"]`, wantPhrase: []string{"see ticket", "n/a"}},
		{name: "empty banned list means nothing banned", block: "banned: []", wantPhrase: []string{}},
		{name: "unknown banned scalar is rejected", block: "banned: strict", wantErr: schemas.ErrInvalidBannedForm},
		{name: "banned map is rejected", block: "banned: {fix: true}", wantErr: schemas.ErrInvalidBannedForm},
		{name: "explicit null banned is rejected", block: "banned: null", wantErr: schemas.ErrInvalidBannedForm},
		{name: "bare banned key is rejected", block: "banned:", wantErr: schemas.ErrInvalidBannedForm},
		{name: "unknown justification key is rejected", block: "min_lenght: 5", wantAnyErr: true},
		{name: "punctuation-only phrase is rejected", block: `banned: ["..."]`, wantErr: ErrInvalidBreakGlassJustification},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			shared := `version: 1
config_type: shared
bucket: {type: filesystem, name: x}
break_glass:
  authorized:
    anyone: true
`
			if tc.block != "" {
				shared += "  justification:\n    " + tc.block + "\n"
			}
			root := writeReeve(t, map[string]string{"shared.yaml": shared, "pulumi.yaml": minimalPulumi()})
			cfg, err := Load(root)
			if err == nil {
				err = cfg.Validate()
			}
			if tc.wantAnyErr {
				if err == nil {
					t.Fatal("want an error, got nil")
				}
				return
			}
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("want %v, got %v", tc.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			j := cfg.Shared.BreakGlass.Justification
			if (tc.wantMin == nil) != (j.MinLength == nil) || (tc.wantMin != nil && *tc.wantMin != *j.MinLength) {
				t.Fatalf("min_length = %v, want %v", j.MinLength, tc.wantMin)
			}
			if j.Banned.UseDefault != tc.wantDef {
				t.Fatalf("banned default = %v, want %v", j.Banned.UseDefault, tc.wantDef)
			}
			if strings.Join(j.Banned.Phrases, "|") != strings.Join(tc.wantPhrase, "|") || (tc.wantPhrase == nil) != (j.Banned.Phrases == nil) {
				t.Fatalf("banned phrases = %#v, want %#v", j.Banned.Phrases, tc.wantPhrase)
			}
		})
	}
}

func TestBannedJustificationsRoundTrip(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"banned: default\n", "banned:\n    - because\n    - n/a\n"} {
		var v schemas.BreakGlassJustificationYAML
		if err := yaml.Unmarshal([]byte(in), &v); err != nil {
			t.Fatal(err)
		}
		out, err := yaml.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if string(out) != in {
			t.Fatalf("round trip: got %q, want %q", out, in)
		}
	}
	out, err := yaml.Marshal(schemas.BreakGlassJustificationYAML{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "{}" {
		t.Fatalf("unset banned must be omitted, got %q", out)
	}
}

func ptr(n int) *int { return &n }
