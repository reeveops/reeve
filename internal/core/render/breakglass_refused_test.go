package render

import (
	"strings"
	"testing"

	"github.com/reeveops/reeve/internal/core/breakglass"
)

func TestBreakGlassRefusedGolden(t *testing.T) {
	cases := []struct {
		golden        string
		policy        breakglass.JustificationPolicy
		justification string
	}{
		{"breakglass_refused_empty.md", breakglass.DefaultJustificationPolicy(), "   "},
		{"breakglass_refused_min_length.md", breakglass.DefaultJustificationPolicy(), "asap"},
		{"breakglass_refused_banned.md", breakglass.JustificationPolicy{MinLength: 10, Banned: breakglass.DefaultBanned}, "N/A."},
	}
	for _, tc := range cases {
		t.Run(tc.golden, func(t *testing.T) {
			err := breakglass.CheckJustification(tc.policy, tc.justification)
			if err == nil {
				t.Fatal("want a refusal")
			}
			got := BreakGlassRefused(err.Error())
			if !strings.HasPrefix(got, BreakGlassRefusedMarker+"\n") {
				t.Fatalf("missing marker: %q", got)
			}
			assertGolden(t, tc.golden, got)
		})
	}
}
