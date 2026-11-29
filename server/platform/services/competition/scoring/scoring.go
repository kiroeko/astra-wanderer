// Package scoring defines deterministic policies for primary and secondary scores.
package scoring

import "errors"

type Order string

const (
	Ascending  Order = "ascending"
	Descending Order = "descending"
)

type Rule string

const (
	Replace   Rule = "replace"
	Best      Rule = "best"
	Increment Rule = "increment"
	Decrement Rule = "decrement"
)

// MaxScore keeps both score fields exact for int64 and JavaScript number consumers.
const MaxScore = 1<<53 - 1

var (
	ErrInvalid  = errors.New("invalid score or score policy")
	ErrOverflow = errors.New("score exceeds the supported range")
)

// Value is one coherent pair of primary and secondary scores.
type Value struct {
	Score     int64 `json:"score"`
	Secondary int64 `json:"secondary_score"`
}

func Valid(score int64) bool { return score >= -MaxScore && score <= MaxScore }

// Normalize validates a policy and supplies the default descending best score.
func Normalize(order Order, rule Rule) (Order, Rule, error) {
	if order == "" {
		order = Descending
	}
	if rule == "" {
		rule = Best
	}
	if order != Ascending && order != Descending {
		return "", "", ErrInvalid
	}
	switch rule {
	case Best, Replace, Increment, Decrement:
		return order, rule, nil
	default:
		return "", "", ErrInvalid
	}
}

// Apply updates both scores together. When no prior score exists, the score
// starts at zero and the first valid submission is reported as applied.
func Apply(order Order, rule Rule, previous, input Value, exists bool) (Value, bool, error) {
	order, rule, err := Normalize(order, rule)
	if err != nil || !Valid(input.Score) || !Valid(input.Secondary) {
		return Value{}, false, ErrInvalid
	}
	if !exists {
		previous = Value{}
	} else if !Valid(previous.Score) || !Valid(previous.Secondary) {
		return Value{}, false, ErrInvalid
	}
	current := input
	switch rule {
	case Best:
		if exists {
			better := input.Score > previous.Score || input.Score == previous.Score && input.Secondary > previous.Secondary
			if order == Ascending {
				better = input.Score < previous.Score || input.Score == previous.Score && input.Secondary < previous.Secondary
			}
			if !better {
				return previous, false, nil
			}
		}
	case Increment, Decrement:
		if input.Score < 0 || input.Secondary < 0 {
			return Value{}, false, ErrInvalid
		}
		if rule == Decrement {
			current = Value{Score: -input.Score, Secondary: -input.Secondary}
		}
		current.Score += previous.Score
		current.Secondary += previous.Secondary
		if !Valid(current.Score) || !Valid(current.Secondary) {
			return Value{}, false, ErrOverflow
		}
	}
	return current, !exists || current != previous, nil
}

// OptionalValue reads a complete score pair from nullable columns.
func OptionalValue(score, secondary *int64) *Value {
	if score == nil || secondary == nil {
		return nil
	}
	return &Value{Score: *score, Secondary: *secondary}
}
