package game

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

// PrepareAccountImportData selects restorable, owned game state from a v1
// account archive. Submitted actions and rewarded drops remain historical.
func PrepareAccountImportData(raw json.RawMessage, sourceCharacters []string) (backend.AccountImportGamePlan, error) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return backend.AccountImportGamePlan{}, nil
	}
	var archive accountGameExport
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&archive); err != nil || decoder.Decode(new(any)) != io.EOF {
		return backend.AccountImportGamePlan{}, backend.ErrInvalid
	}
	var plan backend.AccountImportGamePlan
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
			return backend.AccountImportGamePlan{}, backend.ErrInvalid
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
		return backend.AccountImportGamePlan{}, err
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
	if !backend.ValidKey(world.ID, 64) || err != nil || revision == 0 ||
		strconv.FormatUint(revision, 10) != world.Revision || world.Plots == nil || len(world.Plots) > farm.PlotCount {
		return nil, false, backend.ErrInvalid
	}
	owned := make(map[string]bool, len(characterIDs))
	for _, character := range characterIDs {
		owned[character] = true
	}
	plots := make(map[string]farm.Crop, len(world.Plots))
	hasVisitors := false
	for plot, crop := range world.Plots {
		if !farm.ValidPlot(plot) || crop.ReadyAt.IsZero() || crop.Planter != "" && !owned[crop.Planter] {
			return nil, false, fmt.Errorf("farm plot: %w", backend.ErrInvalid)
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
			return backend.ErrInvalid
		}
		crop.Planter = planter
		mapped[plot] = crop
	}

	const farmWorldQuery = `SELECT id, format_version, state_data FROM world_states
		WHERE owner_id = $1 AND mode_key = $2 FOR UPDATE`
	var id string
	var format uint32
	var stateData []byte
	err = tx.QueryRowContext(ctx, farmWorldQuery, account, farm.Mode).Scan(&id, &format, &stateData)
	if backend.IsMissing(err) {
		var inserted bool
		inserted, err = createRestoredFarm(ctx, tx, account, mapped)
		if err != nil || inserted {
			return err
		}
		err = tx.QueryRowContext(ctx, farmWorldQuery, account, farm.Mode).Scan(&id, &format, &stateData)
	}
	if err != nil {
		return err
	}
	if format != 1 {
		return backend.ErrConflict
	}
	state, err := farm.Load(stateData)
	if err != nil {
		return err
	}
	for plot, crop := range state.Plots {
		if owned[crop.Planter] {
			continue
		}
		if _, overlap := mapped[plot]; overlap {
			return fmt.Errorf("visitor's farm plot %s: %w", plot, backend.ErrConflict)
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
	updated, err := tx.ExecContext(ctx, `UPDATE world_states SET state_data = $2, revision = revision + 1
		WHERE id = $1 AND revision BETWEEN 1 AND 18446744073709551614`, id, data)
	return backend.ChangedSave(updated, err)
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

func createRestoredFarm(ctx context.Context, tx *sql.Tx, account string, plots map[string]farm.Crop) (bool, error) {
	data, err := json.Marshal(farm.State{Plots: plots})
	if err != nil {
		return false, err
	}
	inserted, err := tx.ExecContext(ctx, `INSERT INTO world_states (id, owner_id, mode_key, format_version, state_data)
		VALUES ($1, $2, $3, 1, $4) ON CONFLICT (owner_id, mode_key) DO NOTHING`, rand.Text(), account, farm.Mode, data)
	if err != nil {
		return false, err
	}
	count, err := inserted.RowsAffected()
	return count == 1, err
}
