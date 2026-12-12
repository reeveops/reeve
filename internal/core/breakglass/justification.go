package breakglass

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DefaultMinLength is the minimum justification length, in characters after
// trimming whitespace, when break_glass.justification.min_length is unset.
// "prod is down" (12) passes.
const DefaultMinLength = 10

// BannedDefaultKeyword is the config and flag value that selects
// DefaultBanned instead of a custom list.
const BannedDefaultKeyword = "default"

// DefaultBanned is the documented example list of low-effort
// justifications, selected with `banned: default`. Off unless configured.
var DefaultBanned = []string{"because", "n/a", "na", "needed", "fix", "urgent", "asap"}

// Justification rules, reported in JustificationError.Rule and the log.
const (
	RuleEmpty     = "empty"
	RuleBanned    = "banned"
	RuleMinLength = "min_length"
)

// JustificationPolicy is the resolved justification policy.
type JustificationPolicy struct {
	// MinLength is the minimum character count after trimming whitespace.
	// 0 disables the length check; the empty check always applies.
	MinLength int
	// Banned lists phrases refused as a whole justification. Empty means
	// no banned phrases.
	Banned []string
}

// DefaultJustificationPolicy is the policy when nothing is configured.
func DefaultJustificationPolicy() JustificationPolicy {
	return JustificationPolicy{MinLength: DefaultMinLength}
}

// JustificationError is a refused justification. Branch on Rule (via
// errors.As), never on the message.
type JustificationError struct {
	// Rule is RuleEmpty, RuleBanned, or RuleMinLength.
	Rule string
	// MinLength is the policy minimum at the time of the check.
	MinLength int
	// Length is the trimmed justification length in characters.
	Length int
	// Phrase is the configured banned phrase that matched (RuleBanned).
	Phrase string
}

// Error is the one short line shown in both the CI log and the PR comment:
// what was refused, the rule, and the fix.
func (e *JustificationError) Error() string {
	var what string
	switch e.Rule {
	case RuleEmpty:
		what = "the justification is empty"
	case RuleBanned:
		what = fmt.Sprintf("the justification %q is a banned phrase", e.Phrase)
	default:
		what = fmt.Sprintf("the justification is %d characters. The minimum is %d", e.Length, e.MinLength)
	}
	fix := "Write a real reason"
	if e.MinLength > 0 {
		fix += fmt.Sprintf(" of at least %d characters", e.MinLength)
	}
	return fmt.Sprintf("%s. %s, then comment `%s` again.", what, fix, Usage)
}

// CheckJustification applies the policy to a justification. Pure. Order:
// empty, banned, then minimum length, so "n/a" is reported as the banned
// phrase it is rather than only as too short.
func CheckJustification(p JustificationPolicy, justification string) error {
	trimmed := strings.TrimSpace(justification)
	length := utf8.RuneCountInString(trimmed)
	if trimmed == "" {
		return &JustificationError{Rule: RuleEmpty, MinLength: p.MinLength}
	}
	if len(p.Banned) > 0 {
		norm := NormalizeJustification(trimmed)
		for _, phrase := range p.Banned {
			if np := NormalizeJustification(phrase); np != "" && np == norm {
				return &JustificationError{Rule: RuleBanned, MinLength: p.MinLength, Length: length, Phrase: strings.TrimSpace(phrase)}
			}
		}
	}
	if p.MinLength > 0 && length < p.MinLength {
		return &JustificationError{Rule: RuleMinLength, MinLength: p.MinLength, Length: length}
	}
	return nil
}

// NormalizeJustification lowercases s, removes punctuation, and collapses
// and trims whitespace. Banned-phrase matching compares normalized forms,
// so "N/A." and "na" both match "n/a".
func NormalizeJustification(s string) string {
	stripped := strings.Map(func(r rune) rune {
		if unicode.IsPunct(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
	return strings.Join(strings.Fields(stripped), " ")
}

// ResolveBanned expands a configured banned setting: useDefault selects a
// copy of DefaultBanned, otherwise phrases is returned as given.
func ResolveBanned(useDefault bool, phrases []string) []string {
	if useDefault {
		return append([]string(nil), DefaultBanned...)
	}
	return phrases
}
