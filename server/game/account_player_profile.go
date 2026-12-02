package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type accountPlayerProfile struct {
	PlayerAppearance
	Showcase []string            `json:"showcase"`
	Unlocked map[string][]string `json:"unlocked"`
}

func (profile accountPlayerProfile) valid(roster []string) bool {
	if len(profile.Showcase) != showcaseSize || !validPlayerSignature(profile.Signature) ||
		profile.Birthday != nil && !profile.Birthday.valid() {
		return false
	}
	for _, character := range profile.Showcase {
		if character != "" && !slices.Contains(roster, character) {
			return false
		}
	}
	if !slices.Contains(profile.Unlocked["avatar"], profile.Avatar) ||
		!slices.Contains(profile.Unlocked["background"], profile.Background) ||
		profile.Frame != "" && !slices.Contains(profile.Unlocked["frame"], profile.Frame) ||
		profile.Title != "" && !slices.Contains(profile.Unlocked["title"], profile.Title) {
		return false
	}
	for kind, items := range profile.Unlocked {
		switch kind {
		case "avatar", "background", "frame", "title":
		default:
			return false
		}
		for i, item := range items {
			if !keys.Valid(item, 64) || slices.Contains(items[:i], item) {
				return false
			}
		}
	}
	return true
}

func exportPlayerPresentation(ctx context.Context, tx *sql.Tx, account string, archive *accountPlayerSaveExport) error {
	card, err := readPlayerCard(ctx, tx, account)
	if err != nil {
		return err
	}
	unlocked, err := readProfileUnlocks(ctx, tx, account)
	if err != nil {
		return err
	}
	archive.Profile = accountPlayerProfile{PlayerAppearance: card.PlayerAppearance, Showcase: card.Showcase, Unlocked: unlocked}
	rows, err := tx.QueryContext(ctx, "SELECT activity_key,selection FROM dungeon_lineups WHERE account_id=$1", account)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var raw []byte
		var selection DungeonSelection
		if err := rows.Scan(&key, &raw); err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &selection); err != nil {
			return err
		}
		if archive.DungeonLineups == nil {
			archive.DungeonLineups = make(map[string]DungeonSelection)
		}
		archive.DungeonLineups[key] = selection
	}
	return rows.Err()
}

func validArchivedDungeonLineups(lineups map[string]DungeonSelection, roster []string) bool {
	for key, selection := range lineups {
		if !keys.Valid(key, 64) || len(selection.Slots) == 0 || len(selection.Slots) > 3 ||
			selection.Active < 0 || selection.Active >= len(selection.Slots) {
			return false
		}
		var members []string
		for i, slot := range selection.Slots {
			if (slot.Character == "") == (slot.Trial == "") || slices.Contains(selection.Slots[:i], slot) {
				return false
			}
			if slot.Trial != "" {
				if !keys.Valid(slot.Trial, 48) {
					return false
				}
				continue
			}
			if !slices.Contains(roster, slot.Character) {
				return false
			}
			members = append(members, slot.Character)
		}
		for character, slots := range selection.EquipmentOverrides {
			if !slices.Contains(members, character) || len(slots) == 0 {
				return false
			}
			for slot, instance := range slots {
				if !keys.Valid(slot, 32) || instance != "" && !keys.Valid(instance, 64) {
					return false
				}
			}
		}
	}
	return true
}

func restorePlayerPresentation(ctx context.Context, tx *sql.Tx, account string,
	archive accountPlayerSaveExport, mapping map[string]string) error {
	profile := archive.Profile
	if _, err := tx.ExecContext(ctx, `INSERT INTO player_profiles (account_id,avatar,background)
		VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, account, profile.Avatar, profile.Background); err != nil {
		return err
	}
	if err := updateProfileAppearance(ctx, tx, account, profile.PlayerAppearance); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM player_profile_unlocks WHERE account_id=$1", account); err != nil {
		return err
	}
	for kind, items := range profile.Unlocked {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_profile_unlocks (account_id,kind,item_key)
			SELECT $1,$2,item FROM unnest($3::varchar[]) item`, account, kind, items); err != nil {
			return err
		}
	}
	showcase := make([]string, len(profile.Showcase))
	for i, character := range profile.Showcase {
		showcase[i] = mapping[character]
	}
	if err := writeShowcase(ctx, tx, account, showcase); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM dungeon_lineups WHERE account_id=$1", account); err != nil {
		return err
	}
	for key, selection := range archive.DungeonLineups {
		selection.Slots = slices.Clone(selection.Slots)
		for i, slot := range selection.Slots {
			if slot.Character != "" {
				selection.Slots[i].Character = mapping[slot.Character]
			}
		}
		overrides := make(map[string]map[string]string, len(selection.EquipmentOverrides))
		for source, slots := range selection.EquipmentOverrides {
			target, err := characters.ReadOwned(ctx, tx, account, mapping[source])
			if err != nil {
				return err
			}
			save, err := readGrowthEquipment(ctx, tx, target, false, slots)
			if err != nil {
				return err
			}
			for _, instance := range slots {
				if instance != "" && save.Growth.Owned[instance].Item == "" {
					return postgres.ErrInvalid
				}
			}
			overrides[target.ID] = slots
		}
		selection.EquipmentOverrides = overrides
		if err := storeDungeonSelection(ctx, tx, Activity{Key: key}, account, selection); err != nil {
			return err
		}
	}
	return nil
}
