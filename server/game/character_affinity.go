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
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func (start PlayerStart) WithAffinityUnlocks(templates roles.TemplateCatalog) (PlayerStart, error) {
	start.profiles = start.profiles.Clone()
	questOwners := make(map[string]string)
	for _, template := range templates.Definitions() {
		if template.Key == start.template.Key {
			start.initialAffinity = slices.Clone(template.AffinityUnlocks)
		}
		for _, unlock := range template.AffinityUnlocks {
			switch {
			case roles.IsCosmeticUnlock(unlock.Kind):
				if !slices.Contains(start.profiles.Cosmetics[unlock.Kind], unlock.Key) {
					start.profiles.Cosmetics[unlock.Kind] = append(start.profiles.Cosmetics[unlock.Kind], unlock.Key)
				}
			case unlock.Kind == "quest":
				quest, found := start.quests.Find(unlock.Key)
				if !found || quest.AutoAccept || questOwners[unlock.Key] != "" {
					return PlayerStart{}, fmt.Errorf("template %q: affinity quest %q must be manually accepted and have one affinity requirement", template.Key, unlock.Key)
				}
				questOwners[unlock.Key] = template.Key
			}
		}
	}
	for _, quest := range start.quests {
		if quest.Reward != nil && quest.Reward.CharacterTemplate != "" {
			if _, found := templates.Lookup(quest.Reward.CharacterTemplate); !found {
				return PlayerStart{}, fmt.Errorf("quest %q rewards unknown character template %q", quest.Key, quest.Reward.CharacterTemplate)
			}
		}
	}
	return start, nil
}

func grantAffinityCosmetics(ctx context.Context, tx *sql.Tx, profiles profile.Rules, account string, unlocks []roles.AffinityUnlock, level int) error {
	for _, unlock := range unlocks {
		if unlock.Level <= level && roles.IsCosmeticUnlock(unlock.Kind) {
			if err := profiles.UnlockTx(ctx, tx, account, unlock.Kind, unlock.Key); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) applyAffinityExperience(ctx context.Context, tx *sql.Tx, account, character, template, source string, amount int64) error {
	level, err := s.growth.Affinity.AddExperienceTx(ctx, tx, character, source, amount)
	if level == 0 || err != nil {
		return err
	}
	spec, _ := s.templates.Lookup(template)
	return grantAffinityCosmetics(ctx, tx, s.profiles, account, spec.AffinityUnlocks, level)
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

func (s *Service) questAffinityMet(ctx context.Context, db quests.RowReader, account, quest string) (bool, error) {
	for _, template := range s.templates.Definitions() {
		for _, unlock := range template.AffinityUnlocks {
			if unlock.Kind != "quest" || unlock.Key != quest {
				continue
			}
			if len(s.growth.Affinity.Thresholds) != roles.MaxAffinityLevel {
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
