package schemas

import (
	"errors"
	"fmt"

	"gopkg.in/yaml.v3"
)

// BannedDefaultKeyword selects the documented example banned list. It
// matches breakglass.BannedDefaultKeyword.
const BannedDefaultKeyword = "default"

// ErrInvalidBannedForm reports a `banned` value that is neither `default`
// nor a list of phrases.
var ErrInvalidBannedForm = errors.New("break_glass.justification.banned must be `default` or a list of phrases")

// BannedJustifications is `break_glass.justification.banned`: the scalar
// `default` (UseDefault) or a list of phrases.
type BannedJustifications struct {
	UseDefault bool
	Phrases    []string
}

// IsZero reports an unset value, so omitempty drops it on marshal.
func (b BannedJustifications) IsZero() bool {
	return !b.UseDefault && b.Phrases == nil
}

// UnmarshalYAML accepts `default` or a sequence of strings. Any other
// scalar is an error naming both forms, so a typo fails at load instead of
// silently banning nothing.
func (b *BannedJustifications) UnmarshalYAML(node *yaml.Node) error {
	switch node.Kind {
	case yaml.ScalarNode:
		if node.Tag == "!!null" {
			return nil
		}
		if node.Value == BannedDefaultKeyword {
			b.UseDefault = true
			return nil
		}
		return fmt.Errorf("%w: got %q (use `banned: default` for the example list, or a list such as [\"because\", \"n/a\"])", ErrInvalidBannedForm, node.Value)
	case yaml.SequenceNode:
		var phrases []string
		if err := node.Decode(&phrases); err != nil {
			return fmt.Errorf("%w: %v", ErrInvalidBannedForm, err)
		}
		if phrases == nil {
			phrases = []string{}
		}
		b.Phrases = phrases
		return nil
	default:
		return ErrInvalidBannedForm
	}
}

// MarshalYAML writes the same form it reads.
func (b BannedJustifications) MarshalYAML() (any, error) {
	if b.UseDefault {
		return BannedDefaultKeyword, nil
	}
	return b.Phrases, nil
}
