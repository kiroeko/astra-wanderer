package backend

// ScoreValue is one coherent pair of primary and secondary scores.
type ScoreValue struct {
	Score     int64 `json:"score"`
	Secondary int64 `json:"secondary_score"`
}

func validScore(score int64) bool { return score >= -maxScore && score <= maxScore }

func normalizeScorePolicy(order ScoreboardOrder, rule ScoreboardRule) (ScoreboardOrder, ScoreboardRule, error) {
	if order == "" {
		order = ScoreDescending
	}
	if rule == "" {
		rule = ScoreBest
	}
	if order != ScoreAscending && order != ScoreDescending {
		return "", "", ErrInvalid
	}
	switch rule {
	case ScoreBest, ScoreReplace, ScoreIncrement, ScoreDecrement:
		return order, rule, nil
	default:
		return "", "", ErrInvalid
	}
}

func nextScore(order ScoreboardOrder, rule ScoreboardRule, previous, input ScoreValue, exists bool) (ScoreValue, bool, error) {
	if !validScore(input.Score) || !validScore(input.Secondary) {
		return ScoreValue{}, false, ErrInvalid
	}
	current := input
	switch rule {
	case ScoreBest:
		if exists {
			better := input.Score > previous.Score || input.Score == previous.Score && input.Secondary > previous.Secondary
			if order == ScoreAscending {
				better = input.Score < previous.Score || input.Score == previous.Score && input.Secondary < previous.Secondary
			}
			if !better {
				return previous, false, nil
			}
		}
	case ScoreIncrement, ScoreDecrement:
		if input.Score < 0 || input.Secondary < 0 {
			return ScoreValue{}, false, ErrInvalid
		}
		if rule == ScoreDecrement {
			current = ScoreValue{Score: -input.Score, Secondary: -input.Secondary}
		}
		current.Score += previous.Score
		current.Secondary += previous.Secondary
		if !validScore(current.Score) || !validScore(current.Secondary) {
			return ScoreValue{}, false, ErrConflict
		}
	}
	return current, !exists || current != previous, nil
}
