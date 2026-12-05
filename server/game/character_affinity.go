package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const maxAffinityLevel = 8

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

type affinityView struct {
	Level          int              `json:"level"`
	Experience     int64            `json:"experience"`
	NextExperience int64            `json:"next_experience,omitempty"`
	Unlocked       []AffinityUnlock `json:"unlocked"`
}

func defaultAffinityRules() AffinityRules {
	value := int64(10)
	return AffinityRules{Thresholds: []int64{0, 50, 125, 225, 375, 550, 775, 1050}, ExperiencePerKill: &value}
}

func (rules AffinityRules) valid() bool {
	if len(rules.Thresholds) != maxAffinityLevel || rules.Thresholds[0] != 0 ||
		rules.Thresholds[maxAffinityLevel-1] > maxGrowthXP || rules.ExperiencePerKill == nil ||
		*rules.ExperiencePerKill < 0 || *rules.ExperiencePerKill > maxGrowthXP {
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
		if unlock.Level < 1 || unlock.Level > maxAffinityLevel || !keys.Valid(unlock.Key, 64) ||
			seen[key] || len(unlock.Content) > 8192 {
			return false
		}
		seen[key] = true
	}
	return true
}

func affinityCosmetic(kind string) bool {
	switch kind {
	case "avatar", "frame", "title", "background":
		return true
	default:
		return false
	}
}

func (start PlayerStart) WithAffinityUnlocks(templates TemplateCatalog) (PlayerStart, error) {
	start.profiles = start.profiles.Clone()
	questOwners := make(map[string]string)
	for _, template := range templates.entries {
		if template.Key == start.template.Key {
			start.initialAffinity = slices.Clone(template.AffinityUnlocks)
		}
		for _, unlock := range template.AffinityUnlocks {
			switch {
			case affinityCosmetic(unlock.Kind):
				if !slices.Contains(start.profiles.Cosmetics[unlock.Kind], unlock.Key) {
					start.profiles.Cosmetics[unlock.Kind] = append(start.profiles.Cosmetics[unlock.Kind], unlock.Key)
				}
			case unlock.Kind == "quest":
				quest, found := start.quests.find(unlock.Key)
				if !found || quest.AutoAccept || questOwners[unlock.Key] != "" {
					return PlayerStart{}, fmt.Errorf("template %q: affinity quest %q must be manually accepted and have one affinity requirement", template.Key, unlock.Key)
				}
				questOwners[unlock.Key] = template.Key
			}
		}
	}
	for _, quest := range start.quests {
		if quest.Reward != nil && quest.Reward.CharacterTemplate != "" {
			if _, found := templates.lookup(quest.Reward.CharacterTemplate); !found {
				return PlayerStart{}, fmt.Errorf("quest %q rewards unknown character template %q", quest.Key, quest.Reward.CharacterTemplate)
			}
		}
	}
	return start, nil
}

func readAffinityExperience(ctx context.Context, db questRowReader, character string) (int64, error) {
	var experience int64
	err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT experience FROM player_character_affinity WHERE character_id=$1),0)`, character).Scan(&experience)
	return experience, err
}

func (s *Service) affinityView(ctx context.Context, db questRowReader, template TemplateSpec, character string) (affinityView, error) {
	experience, err := readAffinityExperience(ctx, db, character)
	if err != nil {
		return affinityView{}, err
	}
	thresholds := s.growth.Affinity.Thresholds
	level := unlockedRank(thresholds, experience)
	result := affinityView{Level: level, Experience: experience, Unlocked: []AffinityUnlock{}}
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

func grantAffinityCosmetics(ctx context.Context, tx *sql.Tx, profiles profile.Rules, account string, unlocks []AffinityUnlock, level int) error {
	for _, unlock := range unlocks {
		if unlock.Level <= level && affinityCosmetic(unlock.Kind) {
			if err := profiles.UnlockTx(ctx, tx, account, unlock.Kind, unlock.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) applyAffinityExperience(ctx context.Context, tx *sql.Tx, account, character, template, source string, amount int64) error {
	thresholds := s.growth.Affinity.Thresholds
	if len(thresholds) != maxAffinityLevel || amount == 0 {
		return nil
	}
	maximum := thresholds[len(thresholds)-1]
	// Keep the receipt and the capped experience in one transaction. Lock the
	// experience row before checking the cap so simultaneous kills cannot overpay.
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_affinity (character_id,experience) VALUES ($1,0)
		ON CONFLICT DO NOTHING`, character); err != nil {
		return err
	}
	var current int64
	if err := tx.QueryRowContext(ctx, `SELECT experience FROM player_character_affinity WHERE character_id=$1 FOR UPDATE`, character).Scan(&current); err != nil {
		return err
	}
	if current >= maximum {
		return nil
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO player_affinity_grants (character_id,source) VALUES ($1,$2) ON CONFLICT DO NOTHING`, character, source)
	if err != nil {
		return err
	}
	if inserted, err := result.RowsAffected(); err != nil || inserted == 0 {
		return err
	}
	next := min(maximum, current+amount)
	if _, err := tx.ExecContext(ctx, `UPDATE player_character_affinity SET experience=$2 WHERE character_id=$1`, character, next); err != nil {
		return err
	}
	spec, _ := s.templates.lookup(template)
	return grantAffinityCosmetics(ctx, tx, s.profiles, account, spec.AffinityUnlocks, unlockedRank(thresholds, next))
}

func (s *Service) awardDefeatAffinity(ctx context.Context, tx *sql.Tx, rewards exploration.GuardRewards, defeat exploration.GuardDefeat) error {
	experience := s.growth.Affinity.ExperiencePerKill
	if defeat.Affinity != nil {
		experience = defeat.Affinity
	}
	if experience == nil || *experience <= 0 || len(defeat.Rosters) == 0 {
		return nil
	}
	credited := make(map[string]string)
	for _, roster := range defeat.Rosters {
		if !slices.Contains(defeat.Contributors, roster.Principal) {
			return postgres.ErrInvalid
		}
		for _, id := range roster.Characters {
			if principal := credited[id]; principal != "" && principal != roster.Principal {
				return postgres.ErrInvalid
			}
			credited[id] = roster.Principal
		}
	}
	for _, id := range slices.Sorted(maps.Keys(credited)) {
		var account, template string
		err := tx.QueryRowContext(ctx, `SELECT c.account_id,c.template_key FROM characters c
			JOIN characters p ON p.account_id=c.account_id AND p.id=$2
			JOIN accounts a ON a.id=c.account_id AND a.deletion_requested_at IS NULL
			JOIN player_profiles profile ON profile.account_id=c.account_id WHERE c.id=$1`, id, credited[id]).Scan(&account, &template)
		if postgres.IsMissing(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := s.applyAffinityExperience(ctx, tx, account, id, template, rewards.DefeatKey(defeat.Guard), *experience); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) questAffinityMet(ctx context.Context, db questRowReader, account, quest string) (bool, error) {
	for _, template := range s.templates.entries {
		for _, unlock := range template.AffinityUnlocks {
			if unlock.Kind != "quest" || unlock.Key != quest {
				continue
			}
			if len(s.growth.Affinity.Thresholds) != maxAffinityLevel {
				return false, errors.New("affinity thresholds are not configured")
			}
			var eligible bool
			err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM characters c
				LEFT JOIN player_character_affinity a ON a.character_id=c.id
				WHERE c.account_id=$1 AND c.template_key=$2 AND COALESCE(a.experience,0)>=$3)`,
				account, template.Key, s.growth.Affinity.Thresholds[unlock.Level-1]).Scan(&eligible)
			return eligible, err
		}
	}
	return true, nil
}
