package tournaments

import (
	"context"
	"crypto/rand"
	"database/sql"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

type ScoringKind string

const (
	Wins   ScoringKind = "wins"
	Scores ScoringKind = "score"
)

// ScoringPolicy fixes the scoring policy for one scheduled instance or series.
type ScoringPolicy struct {
	Scoring ScoringKind   `json:"scoring"`
	Order   scoring.Order `json:"sort_order"`
	Rule    scoring.Rule  `json:"score_rule"`
}

func (policy ScoringPolicy) normalize() (ScoringPolicy, error) {
	switch policy.Scoring {
	case "", Wins:
		if policy.Order != "" && policy.Order != scoring.Descending ||
			policy.Rule != "" && policy.Rule != scoring.Increment {
			return ScoringPolicy{}, ErrInvalid
		}
		return ScoringPolicy{Scoring: Wins, Order: scoring.Descending, Rule: scoring.Increment}, nil
	case Scores:
		var err error
		policy.Order, policy.Rule, err = scoring.Normalize(policy.Order, policy.Rule)
		return policy, scoreError(err)
	default:
		return ScoringPolicy{}, ErrInvalid
	}
}

type Schedule struct {
	ScoringPolicy
	Mode        string           `json:"mode"`
	Name        string           `json:"name"`
	StartsAt    time.Time        `json:"starts_at"`
	EndsAt      time.Time        `json:"ends_at"`
	RewardGold  int64            `json:"reward_gold"`
	RewardItem  assets.ItemStack `json:"reward_item"`
	MaxEntrants uint32           `json:"max_entrants"`
	MaxAttempts uint32           `json:"max_attempts"`
}

type Instance struct {
	Schedule
	ID           string     `json:"id"`
	SeriesID     string     `json:"series_id,omitempty"`
	Winner       string     `json:"winner,omitempty"`
	SettledAt    *time.Time `json:"settled_at,omitempty"`
	CanceledAt   *time.Time `json:"canceled_at,omitempty"`
	EntrantCount uint64     `json:"entrant_count"`
}

const tournamentColumns = `id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty,
	COALESCE(series_id, ''), COALESCE(winner_id, ''), settled_at, canceled_at, max_entrants, max_attempts, entrant_count, scoring, sort_order, score_rule`

func scanTournament(row rowScanner) (Instance, error) {
	var t Instance
	err := row.Scan(&t.ID, &t.Mode, &t.Name, &t.StartsAt, &t.EndsAt,
		&t.RewardGold, &t.RewardItem.Key, &t.RewardItem.Quantity, &t.SeriesID, &t.Winner, &t.SettledAt, &t.CanceledAt,
		&t.MaxEntrants, &t.MaxAttempts, &t.EntrantCount,
		&t.Scoring, &t.Order, &t.Rule)
	if isMissing(err) {
		return Instance{}, ErrNotFound
	}
	return t, err
}

func CreateTx(ctx context.Context, tx *sql.Tx, input Schedule) (Instance, error) {
	var err error
	input.ScoringPolicy, err = input.ScoringPolicy.normalize()
	if err != nil {
		return Instance{}, err
	}
	input.Name = strings.TrimSpace(input.Name)
	input.StartsAt = input.StartsAt.UTC().Truncate(time.Microsecond)
	input.EndsAt = input.EndsAt.UTC().Truncate(time.Microsecond)
	if !keys.Valid(input.Mode, 64) || !keys.ValidDisplayName(input.Name) || !input.StartsAt.Before(input.EndsAt) ||
		input.StartsAt.Year() < 1000 || input.EndsAt.Year() > 9999 || !input.EndsAt.After(time.Now()) ||
		!validTournamentReward(input.RewardGold, input.RewardItem) {
		return Instance{}, ErrInvalid
	}
	t := Instance{ID: rand.Text(), Schedule: input}
	if _, err := tx.ExecContext(ctx, `INSERT INTO tournaments
			(id, mode_key, name, starts_at, ends_at, reward_gold, reward_item, reward_qty, max_entrants, max_attempts, scoring, sort_order, score_rule)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`, t.ID, t.Mode, t.Name, t.StartsAt, t.EndsAt,
		t.RewardGold, t.RewardItem.Key, t.RewardItem.Quantity, t.MaxEntrants, t.MaxAttempts, t.Scoring, t.Order, t.Rule); err != nil {
		return Instance{}, duplicateRecord(err)
	}
	return t, nil
}

func validTournamentReward(gold int64, item assets.ItemStack) bool {
	return gold >= 0 && gold <= 1_000_000 && item.Quantity >= 0 && item.Quantity <= 1_000_000 &&
		(item.Quantity == 0 && item.Key == "" || item.Quantity > 0 && keys.Valid(item.Key, 64)) &&
		(gold > 0 || item.Quantity > 0)
}
