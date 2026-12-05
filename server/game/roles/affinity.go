package roles

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const MaxAffinityLevel = 8

type AffinityRules struct {
	Thresholds        []int64 `json:"thresholds"`
	ExperiencePerKill *int64  `json:"experience_per_kill"`
}

type AffinityUnlock struct {
	Level   int    `json:"level"`
	Kind    string `json:"kind"`
	Key     string `json:"key"`
	Content string `json:"content,omitempty"`
}

type AffinityView struct {
	Level          int              `json:"level"`
	Experience     int64            `json:"experience"`
	NextExperience int64            `json:"next_experience,omitempty"`
	Unlocked       []AffinityUnlock `json:"unlocked"`
}

func DefaultAffinityRules() AffinityRules {
	value := int64(10)
	return AffinityRules{Thresholds: []int64{0, 50, 125, 225, 375, 550, 775, 1050}, ExperiencePerKill: &value}
}

func (rules AffinityRules) Valid() bool {
	if len(rules.Thresholds) != MaxAffinityLevel || rules.Thresholds[0] != 0 ||
		rules.Thresholds[MaxAffinityLevel-1] > leveling.MaxExperience || rules.ExperiencePerKill == nil ||
		*rules.ExperiencePerKill < 0 || *rules.ExperiencePerKill > leveling.MaxExperience {
		return false
	}
	for i := 1; i < len(rules.Thresholds); i++ {
		if rules.Thresholds[i] <= rules.Thresholds[i-1] {
			return false
		}
	}
	return true
}

func validAffinityUnlocks(unlocks []AffinityUnlock) bool {
	seen := make(map[[2]string]bool, len(unlocks))
	for _, unlock := range unlocks {
		switch unlock.Kind {
		case "text", "voice", "lore", "avatar", "frame", "title", "background", "quest":
		default:
			return false
		}
		key := [2]string{unlock.Kind, unlock.Key}
		if unlock.Level < 1 || unlock.Level > MaxAffinityLevel || !keys.Valid(unlock.Key, 64) ||
			seen[key] || len(unlock.Content) > 8192 {
			return false
		}
		seen[key] = true
	}
	return true
}

func IsCosmeticUnlock(kind string) bool {
	switch kind {
	case "avatar", "frame", "title", "background":
		return true
	default:
		return false
	}
}

type rowReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func ReadAffinityExperience(ctx context.Context, db rowReader, character string) (int64, error) {
	var experience int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT experience FROM player_character_affinity WHERE character_id=$1),0)`, character).Scan(&experience)
	return experience, err
}

func (rules AffinityRules) View(ctx context.Context, db rowReader, template TemplateSpec, character string) (AffinityView, error) {
	experience, err := ReadAffinityExperience(ctx, db, character)
	if err != nil {
		return AffinityView{}, err
	}
	thresholds := rules.Thresholds
	level := progression.LevelAt(thresholds, experience)
	result := AffinityView{Level: level, Experience: experience, Unlocked: []AffinityUnlock{}}
	if level < len(thresholds) {
		result.NextExperience = thresholds[level]
	}
	for _, unlock := range template.AffinityUnlocks {
		if unlock.Level <= level {
			result.Unlocked = append(result.Unlocked, unlock)
		}
	}
	return result, nil
}

func (rules AffinityRules) AddExperienceTx(ctx context.Context, tx *sql.Tx, character, source string, amount int64) (level int, err error) {
	thresholds := rules.Thresholds
	if len(thresholds) != MaxAffinityLevel || amount == 0 {
		return 0, nil
	}
	maximum := thresholds[len(thresholds)-1]
	// Keep the receipt and the capped experience in one transaction. Lock the
	// experience row before checking the cap so simultaneous kills cannot overpay.
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_affinity (character_id,experience) VALUES ($1,0)
		ON CONFLICT DO NOTHING`, character); err != nil {
		return 0, err
	}
	var current int64
	if err := tx.QueryRowContext(ctx, `SELECT experience FROM player_character_affinity WHERE character_id=$1 FOR UPDATE`, character).Scan(&current); err != nil {
		return 0, err
	}
	if current >= maximum {
		return 0, nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO player_affinity_grants (character_id,source) VALUES ($1,$2) ON CONFLICT DO NOTHING`, character, source)
	if err != nil {
		return 0, err
	}
	if inserted, err := result.RowsAffected(); err != nil || inserted == 0 {
		return 0, err
	}
	next := min(maximum, current+amount)
	if _, err := tx.ExecContext(ctx, `UPDATE player_character_affinity SET experience=$2 WHERE character_id=$1`, character, next); err != nil {
		return 0, err
	}
	return progression.LevelAt(thresholds, next), nil
}

func ImportAffinityTx(ctx context.Context, tx *sql.Tx, account string, experience map[string]int64, mapping map[string]string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_character_affinity b USING characters c WHERE b.character_id=c.id AND c.account_id=$1`, account); err != nil {
		return err
	}
	for _, character := range slices.Sorted(maps.Keys(experience)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_affinity (character_id,experience) VALUES ($1,$2)`,
			mapping[character], experience[character]); err != nil {
			return err
		}
	}
	return nil
}
