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
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// PrepareAccountImportData selects restorable, owned game state from a v1
// account archive. Submitted actions and rewarded drops remain historical.
func PrepareAccountImportData(raw json.RawMessage, sourceCharacters []string) (accountrestore.GamePlan, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return accountrestore.GamePlan{}, nil
	}
	var archive accountGameExport
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&archive); err != nil || decoder.Decode(new(any)) != io.EOF {
		return accountrestore.GamePlan{}, postgres.ErrInvalid
	}
	var plan accountrestore.GamePlan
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
	plan.Sections = []string{"game_data.farm_world"}
	plan.Apply = func(ctx context.Context, tx *sql.Tx, account string, characters map[string]string) error {
		return restoreAccountFarm(ctx, tx, account, plots, characters)
	}
	return plan, nil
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
