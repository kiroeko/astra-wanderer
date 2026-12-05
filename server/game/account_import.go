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
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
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
			!player.WorldProgress.ValidArchive() || !player.Stamina.Valid() || !player.Backpack.Valid() || player.Health != nil ||
			!start.progression.ValidLevelMilestones(player.WorldProgress, player.LevelMilestones) ||
			player.OverflowExperience < 0 || player.OverflowExperience >= progression.MaxExperience ||
			player.OverflowExperience > 0 && player.UnlockedWorldLevel != progression.MaxWorldLevel ||
			!player.Profile.Valid(sourceCharacters) ||
			player.RequiredQuest != nil || player.MainQuest != nil || len(player.ActiveQuests) != 0 || player.Dialogue != nil ||
			!validImportedQuests(start.quests, player.Quests) ||
			!quests.ValidItemDeliveries(start.quests, start.inventoryRules(), player.QuestItemDeliveries) ||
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
	if archive.ResumeHomeMap != "" {
		if err := tx.QueryRowContext(ctx, `SELECT h.world_id FROM player_home_worlds h JOIN world_states w ON w.id=h.world_id
			WHERE w.owner_id=$1 AND w.mode_key=$2`, account, archive.ResumeHomeMap).Scan(&save.resumeHomeWorldID); err != nil {
			return err
		}
	}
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
	if err := start.progression.ImportTx(ctx, tx, account, save.WorldProgress, archive.OverflowExperience, archive.LevelMilestones); err != nil {
		return err
	}
	if start.progression.PlayerLevel(save.PlayerExperience, save.UnlockedWorldLevel) >= multiplayerUnlockLevel {
		if err := worlds.UnlockOwnerVisitsTx(ctx, tx, account); err != nil {
			return err
		}
	}
	if err := quests.CloseActiveMainRunTx(ctx, tx, account); err != nil {
		return err
	}
	if err := formations.ImportTx(ctx, tx, account, archive.Formations, mapping); err != nil {
		return err
	}
	if err := quests.ImportTx(ctx, tx, catalog, account, active, archive.Quests, archive.QuestItemDeliveries, questWorlds, mapping); err != nil {
		return err
	}
	if err := profile.ImportTx(ctx, tx, account, archive.Profile, mapping); err != nil {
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
		saved, err := roles.Read(character)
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
	if len(archive.Formations) > formations.Limit || len(archive.Vitals) > len(sourceCharacters) || len(archive.AffinityExperience) > len(sourceCharacters) ||
		len(archive.Objectives)+len(archive.Statistics) > 100_000 {
		return false
	}
	for character, health := range archive.Vitals {
		if !slices.Contains(sourceCharacters, character) || health < 0 || health > 1_000_000 {
			return false
		}
	}
	for character, experience := range archive.AffinityExperience {
		if !slices.Contains(sourceCharacters, character) || experience < 0 || experience > leveling.MaxExperience {
			return false
		}
	}
	if !objectives.ValidArchive(archive.Objectives, archive.Statistics) {
		return false
	}
	active := false
	ids := make(map[string]bool, len(archive.Formations))
	for _, formation := range archive.Formations {
		if !keys.Valid(formation.ID, 64) || ids[formation.ID] || formations.Validate(formation) != nil {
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
	if err := combat.ImportVitalsTx(ctx, tx, account, archive.Vitals, mapping); err != nil {
		return err
	}
	if err := roles.ImportAffinityTx(ctx, tx, account, archive.AffinityExperience, mapping); err != nil {
		return err
	}
	return objectives.ImportTx(ctx, tx, account, archive.Objectives, archive.Statistics)
}

func validImportedQuests(catalog quests.Catalog, cursors []quests.Cursor) bool {
	if len(cursors) > len(catalog) {
		return false
	}
	seen := make(map[string]bool, len(cursors))
	occupied := false
	playing := make(map[string]bool, 2)
	for _, cursor := range cursors {
		quest, found := catalog.Find(cursor.Key)
		index := quest.StepIndex(cursor.Step)
		if !found || seen[cursor.Key] || index < 0 || cursor.Completed && (cursor.Entered || index != len(quest.Steps)-1) ||
			quest.EntryTrigger() == quests.EnterInteract && cursor.Entered && !cursor.EntryAuthorized ||
			cursor.Playing && (playing[quest.Kind] || !cursor.Entered || quest.Steps[index].Dialogue == "") ||
			cursor.Count < 0 || cursor.Count > quest.Steps[index].Defeats ||
			cursor.Entered && questUsesActivitySlot(quest) && occupied ||
			quest.Required && !cursor.Entered && !cursor.Completed {
			return false
		}
		if receipt := cursor.RewardReceipt; receipt != nil && (!cursor.Completed || !receipt.Delivery.Valid() || receipt.GrantedAt.IsZero()) {
			return false
		}
		occupied = occupied || cursor.Entered && questUsesActivitySlot(quest)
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
