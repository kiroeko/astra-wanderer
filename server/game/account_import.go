package game

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// PrepareAccountImportData selects restorable, owned game state from a v1
// account archive. Submitted actions and rewarded drops remain historical.
func PrepareAccountImportData(raw json.RawMessage, sourceCharacters []string) (accountrestore.GamePlan, error) {
	return prepareAccountImportData(raw, sourceCharacters, PlayerStart{})
}

// PrepareAccountImportData on the configured game requires the single player
// save in a v1 archive and checks that its starting world is installed.
func (start PlayerStart) PrepareAccountImportData(raw json.RawMessage, sourceCharacters []string) (accountrestore.GamePlan, error) {
	return prepareAccountImportData(raw, sourceCharacters, start)
}

func prepareAccountImportData(raw json.RawMessage, sourceCharacters []string, start PlayerStart) (accountrestore.GamePlan, error) {
	worldMode := start.mode
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if worldMode != "" {
			return accountrestore.GamePlan{}, postgres.ErrInvalid
		}
		return accountrestore.GamePlan{}, nil
	}
	var archive accountGameExport
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&archive); err != nil || decoder.Decode(new(any)) != io.EOF {
		return accountrestore.GamePlan{}, postgres.ErrInvalid
	}
	var plan accountrestore.GamePlan
	player := archive.PlayerSave
	if worldMode != "" && player == nil {
		return plan, postgres.ErrInvalid
	}
	if player != nil {
		if !keys.Valid(player.WorldID, 64) || !keys.Valid(player.WorldMode, 64) || !keys.Valid(player.ResumeMap, 64) ||
			!slices.Contains(sourceCharacters, player.ProtagonistID) || !slices.Contains(sourceCharacters, player.ResumeCharacterID) ||
			!validArchivedPlayerRank(player.WorldProgress) || !player.Stamina.Valid() || !player.Backpack.Valid() || player.Health != nil ||
			player.OverflowExperience < 0 || player.OverflowExperience >= maxPlayerExperience ||
			player.OverflowExperience > 0 && player.UnlockedWorldLevel != maxWorldLevel ||
			!player.Profile.valid(sourceCharacters) ||
			player.RequiredQuest != nil || player.MainQuest != nil || len(player.ActiveQuests) != 0 || player.Dialogue != nil ||
			!validImportedQuests(start.quests, player.Quests) ||
			!validImportedContinuity(*player, sourceCharacters) || !validImportedWorlds(start, *player, sourceCharacters) {
			return plan, postgres.ErrInvalid
		}
		plan.Sections = append(plan.Sections, "game_data.player_save")
		plan.Apply = func(ctx context.Context, tx *sql.Tx, account string, mapping map[string]string) error {
			return restorePlayerSave(ctx, tx, account, *player, mapping, start)
		}
	}
	for _, history := range []struct {
		key  string
		data json.RawMessage
	}{
		{"game_data.exploration_drops", archive.ExplorationDrops},
		{"game_data.exploration_collection_receipts", archive.CollectionReceipts},
		{"game_data.farm_actions", archive.FarmActions},
	} {
		data := bytes.TrimSpace(history.data)
		if len(data) == 0 || bytes.Equal(data, []byte("null")) {
			continue
		}
		if data[0] != '[' {
			return accountrestore.GamePlan{}, postgres.ErrInvalid
		}
		if len(bytes.TrimSpace(data[1:len(data)-1])) != 0 {
			plan.Skipped = append(plan.Skipped, history.key)
		}
	}
	if archive.FarmWorld == nil {
		return plan, nil
	}
	plots, hasVisitors, err := prepareImportedFarm(archive.FarmWorld, sourceCharacters)
	if err != nil {
		return accountrestore.GamePlan{}, err
	}
	if hasVisitors {
		plan.Skipped = append(plan.Skipped, "game_data.farm_world.visitor_plots")
	}
	plan.Sections = append(plan.Sections, "game_data.farm_world")
	restorePlayer := plan.Apply
	plan.Apply = func(ctx context.Context, tx *sql.Tx, account string, characters map[string]string) error {
		if restorePlayer != nil {
			if err := restorePlayer(ctx, tx, account, characters); err != nil {
				return err
			}
		}
		return restoreAccountFarm(ctx, tx, account, plots, characters)
	}
	return plan, nil
}

func restorePlayerSave(ctx context.Context, tx *sql.Tx, account string, archive accountPlayerSaveExport, mapping map[string]string, start PlayerStart) error {
	catalog := start.quests
	save := archive.PlayerSave
	save.ProtagonistID = mapping[save.ProtagonistID]
	save.ResumeCharacterID = mapping[save.ResumeCharacterID]
	if save.ProtagonistID == "" || save.ResumeCharacterID == "" {
		return postgres.ErrInvalid
	}
	active, questWorlds, err := restoreAccountWorlds(ctx, tx, account, archive, mapping)
	if err != nil {
		return err
	}
	save.WorldID = active
	if err := writePlayerSave(ctx, tx, account, save); err != nil {
		return err
	}
	if err := assets.BindBackpackTx(ctx, tx, account, save.ProtagonistID); err != nil {
		return err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, save.ProtagonistID)
	if err != nil {
		return err
	}
	if err := writer.RestoreBackpack(ctx, archive.Backpack); err != nil {
		return backpack.HTTPError(err)
	}
	if err := validateRestoredEquipment(ctx, tx, account, archive.Backpack.Equipment); err != nil {
		return err
	}
	if err := stamina.ImportSnapshotTx(ctx, tx, account, archive.Stamina); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET player_experience=$2,world_level=$3,unlocked_world_level=$4,
		world_change_after=$5,overflow_experience=$6,world_level_revision=world_level_revision+1 WHERE account_id=$1`,
		account, save.PlayerExperience, save.WorldLevel, save.UnlockedWorldLevel, save.WorldChangeAfter, archive.OverflowExperience); err != nil {
		return err
	}
	if start.progression.playerLevel(save.PlayerExperience, save.UnlockedWorldLevel) >= multiplayerUnlockLevel {
		if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
			return err
		}
	}
	var priorMain string
	err = tx.QueryRowContext(ctx, `SELECT quest_key FROM player_main_quest_runs
		WHERE account_id=$1 AND ended_at IS NULL`, account).Scan(&priorMain)
	if err != nil && !postgres.IsMissing(err) {
		return err
	}
	if priorMain != "" {
		if err := closeMainQuestRun(ctx, tx, account, priorMain); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_formations WHERE account_id=$1`, account); err != nil {
		return err
	}
	for _, saved := range archive.Formations {
		formation := Formation{Name: saved.Name, Active: saved.Active, Characters: make([]string, len(saved.Characters))}
		for i, character := range saved.Characters {
			formation.Characters[i] = mapping[character]
		}
		if _, err := writeFormation(ctx, tx, account, formation); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM player_quests WHERE account_id=$1`, account); err != nil {
		return err
	}
	for _, cursor := range archive.Quests {
		var receipt []byte
		if cursor.RewardReceipt != nil {
			if claimed := cursor.RewardReceipt.Character; claimed != nil {
				reward := *cursor.RewardReceipt
				character := *claimed
				character.CharacterID = mapping[character.CharacterID]
				if character.CharacterID == "" {
					return postgres.ErrInvalid
				}
				reward.Character = &character
				cursor.RewardReceipt = &reward
			}
			var err error
			receipt, err = json.Marshal(cursor.RewardReceipt)
			if err != nil {
				return err
			}
		}
		var origin []byte
		if cursor.Origin != nil {
			var err error
			origin, err = json.Marshal(cursor.Origin)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_quests (account_id,quest_key,step_key,entered,completed,playing,objective_count,world_id,entry_authorized,reward_receipt,origin)
			VALUES ($1,$2,$3,$4,$5,$6,$7,NULLIF($8,''),$9,$10::jsonb,$11::jsonb)`, account, cursor.Key, cursor.Step, cursor.Entered,
			cursor.Completed, cursor.Playing, cursor.Count, questWorlds[cursor.Key], cursor.EntryAuthorized, receipt, origin); err != nil {
			return err
		}
		if quest, _ := catalog.find(cursor.Key); cursor.Entered && quest.Kind == "main" {
			if err := openMainQuestRun(ctx, tx, account, quest.Key, active); err != nil {
				return err
			}
		}
	}
	if err := restorePlayerPresentation(ctx, tx, account, archive, mapping); err != nil {
		return err
	}
	return restoreAccountContinuity(ctx, tx, account, archive, mapping)
}

func validateRestoredEquipment(ctx context.Context, tx *sql.Tx, account string, items []assets.Equipment) error {
	roster, err := characters.List(ctx, tx, account)
	if err != nil {
		return err
	}
	owned := make(map[string]bool, len(items))
	for _, item := range items {
		owned[item.ID] = true
	}
	equipped := make(map[string]bool)
	for _, character := range roster {
		saved, err := readGrowthSave(character)
		if err != nil {
			return errors.Join(postgres.ErrInvalid, err)
		}
		for _, instance := range saved.Growth.Equipment {
			if !owned[instance] || equipped[instance] {
				return postgres.ErrInvalid
			}
			equipped[instance] = true
		}
	}
	return nil
}

func validImportedContinuity(archive accountPlayerSaveExport, sourceCharacters []string) bool {
	if len(archive.Formations) > maxSavedFormations || len(archive.Vitals) > len(sourceCharacters) || len(archive.AffinityExperience) > len(sourceCharacters) ||
		len(archive.Objectives)+len(archive.Statistics) > 100_000 {
		return false
	}
	for character, health := range archive.Vitals {
		if !slices.Contains(sourceCharacters, character) || health < 0 || health > 1_000_000 {
			return false
		}
	}
	for character, experience := range archive.AffinityExperience {
		if !slices.Contains(sourceCharacters, character) || experience < 0 || experience > maxGrowthXP {
			return false
		}
	}
	objectives := make(map[string]bool, len(archive.Objectives))
	for _, tally := range archive.Objectives {
		if !keys.Valid(tally.Key, 64) || objectives[tally.Key] || tally.Count < 1 || tally.Count > maxObjectiveTarget ||
			tally.CompletedAt != nil && tally.CompletedAt.IsZero() {
			return false
		}
		if claim := tally.Claim; claim != nil && (claim.Key != tally.Key || claim.ClaimedAt.IsZero() ||
			tally.CompletedAt == nil || claim.ClaimedAt.Before(*tally.CompletedAt) || !claim.validDelivery()) {
			return false
		}
		objectives[tally.Key] = true
	}
	statistics := make(map[statisticScope]bool, len(archive.Statistics))
	for _, stat := range archive.Statistics {
		if stat.Total < 1 || !stat.statisticScope.valid() || statistics[stat.statisticScope] {
			return false
		}
		statistics[stat.statisticScope] = true
	}
	active := false
	ids := make(map[string]bool, len(archive.Formations))
	for _, formation := range archive.Formations {
		if !keys.Valid(formation.ID, 64) || ids[formation.ID] || validateFormation(formation) != nil {
			return false
		}
		ids[formation.ID] = true
		for _, character := range formation.Characters {
			if !slices.Contains(sourceCharacters, character) {
				return false
			}
		}
		if formation.Active {
			if active || !slices.Contains(formation.Characters, archive.ResumeCharacterID) {
				return false
			}
			active = true
		}
	}
	return active
}

func restoreAccountContinuity(ctx context.Context, tx *sql.Tx, account string, archive accountPlayerSaveExport, mapping map[string]string) error {
	for _, query := range []string{
		`DELETE FROM player_character_vitals v USING characters c WHERE v.character_id=c.id AND c.account_id=$1`,
		`DELETE FROM player_character_affinity b USING characters c WHERE b.character_id=c.id AND c.account_id=$1`,
		`DELETE FROM player_objective_progress WHERE account_id=$1`,
		`DELETE FROM player_stat_counts WHERE account_id=$1`,
	} {
		if _, err := tx.ExecContext(ctx, query, account); err != nil {
			return err
		}
	}
	for _, character := range slices.Sorted(maps.Keys(archive.Vitals)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_vitals (character_id,health) VALUES ($1,$2)`, mapping[character], archive.Vitals[character]); err != nil {
			return err
		}
	}
	for _, character := range slices.Sorted(maps.Keys(archive.AffinityExperience)) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_character_affinity (character_id,experience) VALUES ($1,$2)`,
			mapping[character], archive.AffinityExperience[character]); err != nil {
			return err
		}
	}
	for _, tally := range archive.Objectives {
		var claim []byte
		if tally.Claim != nil {
			var err error
			claim, err = json.Marshal(tally.Claim)
			if err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_objective_progress (account_id,objective_key,progress,completed_at,claim_receipt)
			VALUES ($1,$2,$3,$4,$5::jsonb)`, account, tally.Key, tally.Count, tally.CompletedAt, claim); err != nil {
			return err
		}
	}
	for _, stat := range archive.Statistics {
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_stat_counts (account_id,event_kind,map_key,source_key,total)
			VALUES ($1,$2,$3,$4,$5)`, account, stat.Event, stat.Map, stat.Source, stat.Total); err != nil {
			return err
		}
	}
	return nil
}

func validImportedQuests(catalog questCatalog, cursors []questCursor) bool {
	if len(cursors) > len(catalog) {
		return false
	}
	seen := make(map[string]bool, len(cursors))
	entered, main := false, false
	playing := make(map[string]bool, 2)
	for _, cursor := range cursors {
		quest, found := catalog.find(cursor.Key)
		index := quest.stepIndex(cursor.Step)
		if !found || seen[cursor.Key] || index < 0 || cursor.Completed && (cursor.Entered || index != len(quest.Steps)-1) ||
			quest.entryTrigger() == questEnterInteract && cursor.Entered && !cursor.EntryAuthorized ||
			cursor.Playing && (playing[quest.Kind] || !cursor.Entered || quest.Steps[index].Dialogue == "") ||
			cursor.Count < 0 || cursor.Count > quest.Steps[index].Defeats ||
			cursor.Entered && quest.Kind == "main" && main ||
			cursor.Entered && quest.Kind != "main" && quest.restrictsActivity() && entered ||
			quest.Required && !cursor.Entered && !cursor.Completed {
			return false
		}
		if receipt := cursor.RewardReceipt; receipt != nil && (!cursor.Completed || !receipt.Delivery.Valid() || receipt.GrantedAt.IsZero()) {
			return false
		}
		entered = entered || cursor.Entered && quest.Kind != "main" && quest.restrictsActivity()
		main = main || cursor.Entered && quest.Kind == "main"
		playing[quest.Kind] = playing[quest.Kind] || cursor.Playing
		seen[cursor.Key] = true
	}
	for _, quest := range catalog {
		if quest.Required && !seen[quest.Key] {
			return false
		}
	}
	return true
}

func prepareImportedFarm(world *accountFarmExport, characterIDs []string) (map[string]farm.Crop, bool, error) {
	revision, err := strconv.ParseUint(world.Revision, 10, 64)
	if !keys.Valid(world.ID, 64) || err != nil || revision == 0 ||
		strconv.FormatUint(revision, 10) != world.Revision || world.Plots == nil || len(world.Plots) > farm.PlotCount {
		return nil, false, postgres.ErrInvalid
	}
	owned := make(map[string]bool, len(characterIDs))
	for _, character := range characterIDs {
		owned[character] = true
	}
	plots := make(map[string]farm.Crop, len(world.Plots))
	hasVisitors := false
	for plot, crop := range world.Plots {
		if !farm.ValidPlot(plot) || crop.ReadyAt.IsZero() || crop.Planter != "" && !owned[crop.Planter] {
			return nil, false, fmt.Errorf("farm plot: %w", postgres.ErrInvalid)
		}
		if crop.Planter == "" {
			hasVisitors = true
			continue
		}
		plots[plot] = farm.Crop{Planter: crop.Planter, ReadyAt: crop.ReadyAt.UTC()}
	}
	return plots, hasVisitors, nil
}

func restoreAccountFarm(ctx context.Context, tx *sql.Tx, account string, plots map[string]farm.Crop, characters map[string]string) error {
	owned, err := accountFarmCharacters(ctx, tx, account)
	if err != nil {
		return err
	}
	mapped := make(map[string]farm.Crop, len(plots))
	for plot, crop := range plots {
		planter := characters[crop.Planter]
		if !owned[planter] {
			return postgres.ErrInvalid
		}
		crop.Planter = planter
		mapped[plot] = crop
	}

	saved, err := worlds.LockOwnedTx(ctx, tx, account, farm.Mode, false)
	if errors.Is(err, sql.ErrNoRows) {
		data, err := json.Marshal(farm.State{Plots: mapped})
		if err != nil {
			return err
		}
		_, err = worlds.CreateTx(ctx, tx, account, farm.Mode, false, data)
		if !errors.Is(err, sql.ErrNoRows) {
			return worlds.StateError(err)
		}
		// Concurrent world initialization won the slot. Preserve visitor
		// crops from that document as with any other existing world.
		saved, err = worlds.LockOwnedTx(ctx, tx, account, farm.Mode, false)
	}
	if err != nil {
		return worlds.StateError(err)
	}
	state, err := farm.Load(saved.Data)
	if err != nil {
		return err
	}
	for plot, crop := range state.Plots {
		if owned[crop.Planter] {
			continue
		}
		if _, overlap := mapped[plot]; overlap {
			return fmt.Errorf("visitor's farm plot %s: %w", plot, postgres.ErrConflict)
		}
		mapped[plot] = crop
	}
	if maps.EqualFunc(state.Plots, mapped, func(a, b farm.Crop) bool {
		return a.Planter == b.Planter && a.ReadyAt.Equal(b.ReadyAt)
	}) {
		return nil
	}
	data, err := json.Marshal(farm.State{Plots: mapped})
	if err != nil {
		return err
	}
	_, err = worlds.SaveTx(ctx, tx, saved, data)
	return worlds.StateError(err)
}

func accountFarmCharacters(ctx context.Context, tx *sql.Tx, account string) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE account_id = $1`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		owned[id] = true
	}
	return owned, rows.Err()
}
