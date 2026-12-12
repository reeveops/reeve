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

// UnmarshalYAML decodes `break_glass.justification` by hand. yaml.v3 never
// calls BannedJustifications.UnmarshalYAML for a null value, so a bare
// `banned:` or `banned: null` would otherwise load as "nothing banned".
// Only the mapping level can see that null, so it is rejected here. An
// omitted key and `banned: []` stay valid. Keys are matched by hand because
// Node.Decode does not keep the loader's KnownFields setting.
func (j *BreakGlassJustificationYAML) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode && node.Tag == "!!null" {
		return nil
	}
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("line %d: break_glass.justification must be a mapping", node.Line)
	}
	var out BreakGlassJustificationYAML
	for i := 0; i+1 < len(node.Content); i += 2 {
		key, val := node.Content[i], node.Content[i+1]
		switch key.Value {
		case "min_length":
			if err := val.Decode(&out.MinLength); err != nil {
				return err
			}
		case "banned":
			if val.Kind == yaml.ScalarNode && val.Tag == "!!null" {
				return fmt.Errorf("line %d: %w: got an empty value (use `banned: default` for the example list, a list such as [\"because\", \"n/a\"], or remove the key)", val.Line, ErrInvalidBannedForm)
			}
			if err := val.Decode(&out.Banned); err != nil {
				return err
			}
		default:
			return fmt.Errorf("line %d: field %s not found in type schemas.BreakGlassJustificationYAML", key.Line, key.Value)
		}
	}
	*j = out
	return nil
}
