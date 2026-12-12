package breakglass

import (
	"errors"
	"strings"
	"testing"
)

func TestCheckJustification(t *testing.T) {
	t.Parallel()
	def := DefaultJustificationPolicy()
	withBanned := JustificationPolicy{MinLength: DefaultMinLength, Banned: DefaultBanned}

	cases := []struct {
		name          string
		policy        JustificationPolicy
		justification string
		wantRule      string // "" means accepted
		wantLength    int
		wantPhrase    string
	}{
		{name: "short honest reason passes the default", policy: def, justification: "prod is down"},
		{name: "exactly the minimum passes", policy: def, justification: "0123456789"},
		{name: "surrounding whitespace is not counted", policy: def, justification: "   hotfix   ", wantRule: RuleMinLength, wantLength: 6},
		{name: "below the default is refused", policy: def, justification: "asap", wantRule: RuleMinLength, wantLength: 4},
		{name: "length counts characters, not bytes", policy: def, justification: "сервер упал", wantRule: ""},
		{name: "short multi-byte reason is refused by characters", policy: def, justification: "сервер", wantRule: RuleMinLength, wantLength: 6},
		{name: "empty is refused", policy: def, justification: "", wantRule: RuleEmpty},
		{name: "whitespace-only is refused", policy: def, justification: " \t\n ", wantRule: RuleEmpty},
		{name: "length 0 disables the length check", policy: JustificationPolicy{}, justification: "x"},
		{name: "length 0 still refuses empty", policy: JustificationPolicy{}, justification: "  ", wantRule: RuleEmpty},
		{name: "banned is off by default", policy: JustificationPolicy{}, justification: "fix"},
		{name: "banned phrase is refused before length", policy: withBanned, justification: "fix", wantRule: RuleBanned, wantLength: 3, wantPhrase: "fix"},
		{name: "banned ignores case, whitespace and punctuation", policy: withBanned, justification: "  N/A. ", wantRule: RuleBanned, wantLength: 4, wantPhrase: "n/a"},
		{name: "na matches n/a after punctuation is removed", policy: JustificationPolicy{Banned: []string{"n/a"}}, justification: "NA!", wantRule: RuleBanned, wantLength: 3, wantPhrase: "n/a"},
		{name: "banned word inside a real reason passes", policy: withBanned, justification: "fix the LB target group, prod is down"},
		{name: "custom multi-word phrase", policy: JustificationPolicy{MinLength: 5, Banned: []string{"see ticket"}}, justification: "See   ticket!", wantRule: RuleBanned, wantLength: 13, wantPhrase: "see ticket"},
		{name: "phrase that normalizes to empty never matches", policy: JustificationPolicy{Banned: []string{"..."}}, justification: "!!!"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := CheckJustification(tc.policy, tc.justification)
			if tc.wantRule == "" {
				if err != nil {
					t.Fatalf("want accepted, got %v", err)
				}
				return
			}
			var jerr *JustificationError
			if !errors.As(err, &jerr) {
				t.Fatalf("want *JustificationError, got %T %v", err, err)
			}
			if jerr.Rule != tc.wantRule || jerr.Length != tc.wantLength || jerr.Phrase != tc.wantPhrase || jerr.MinLength != tc.policy.MinLength {
				t.Fatalf("got %+v, want rule=%s length=%d phrase=%q min=%d", jerr, tc.wantRule, tc.wantLength, tc.wantPhrase, tc.policy.MinLength)
			}
		})
	}
}

func TestJustificationErrorMessage(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		err  *JustificationError
		want []string
		not  []string
	}{
		{
			name: "min length names counts and the fix",
			err:  &JustificationError{Rule: RuleMinLength, MinLength: 10, Length: 4},
			want: []string{"is 4 characters", "minimum is 10", "at least 10 characters", Usage},
		},
		{
			name: "banned names the phrase and the fix",
			err:  &JustificationError{Rule: RuleBanned, MinLength: 10, Length: 3, Phrase: "fix"},
			want: []string{`"fix" is a banned phrase`, "at least 10 characters", Usage},
		},
		{
			name: "empty with length off asks for a real reason without a count",
			err:  &JustificationError{Rule: RuleEmpty},
			want: []string{"is empty", "Write a real reason, then"},
			not:  []string{"at least"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			msg := tc.err.Error()
			if strings.Contains(msg, "\n") {
				t.Fatalf("message must be one line: %q", msg)
			}
			for _, w := range tc.want {
				if !strings.Contains(msg, w) {
					t.Fatalf("message %q missing %q", msg, w)
				}
			}
			for _, n := range tc.not {
				if strings.Contains(msg, n) {
					t.Fatalf("message %q must not contain %q", msg, n)
				}
			}
		})
	}
}

func TestNormalizeJustification(t *testing.T) {
	t.Parallel()
	cases := map[string]string{
		"N/A.":          "na",
		"  Because!!  ": "because",
		"see\tticket":   "see ticket",
		"...":           "",
	}
	for in, want := range cases {
		if got := NormalizeJustification(in); got != want {
			t.Errorf("NormalizeJustification(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveBannedDefaultIsACopy(t *testing.T) {
	t.Parallel()
	got := ResolveBanned(true, []string{"ignored"})
	if strings.Join(got, ",") != strings.Join(DefaultBanned, ",") {
		t.Fatalf("got %v, want %v", got, DefaultBanned)
	}
	got[0] = "mutated"
	if DefaultBanned[0] == "mutated" {
		t.Fatal("ResolveBanned must not alias DefaultBanned")
	}
	if got := ResolveBanned(false, []string{"x"}); len(got) != 1 || got[0] != "x" {
		t.Fatalf("custom list not returned: %v", got)
	}
}
