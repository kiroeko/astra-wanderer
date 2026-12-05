package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type accountGameExport struct {
	PlayerSave         *accountPlayerSaveExport `json:"player_save,omitempty"`
	ExplorationDrops   json.RawMessage          `json:"exploration_drops"`
	CollectionReceipts json.RawMessage          `json:"exploration_collection_receipts"`
	FarmActions        json.RawMessage          `json:"farm_actions"`
	FarmWorld          *accountFarmExport       `json:"farm_world,omitempty"`
}

type accountPlayerSaveExport struct {
	PlayerSave
	ResumeHomeMap       string                       `json:"resume_home_map,omitempty"`
	Profile             profile.Snapshot             `json:"profile"`
	OverflowExperience  int64                        `json:"overflow_experience,omitempty"`
	LevelMilestones     []progression.LevelMilestone `json:"level_milestones,omitempty"`
	Stamina             stamina.Snapshot             `json:"stamina"`
	Worlds              []accountWorldExport         `json:"worlds"`
	Quests              []quests.Cursor              `json:"quests"`
	QuestItemDeliveries []quests.ItemDelivery        `json:"quest_item_deliveries,omitempty"`
	Objectives          []objectives.Tally           `json:"objectives,omitempty"`
	Statistics          []objectives.Statistic       `json:"statistics,omitempty"`
	Vitals              map[string]int32             `json:"vitals"`
	AffinityExperience  map[string]int64             `json:"affinity_experience,omitempty"`
	Formations          []formations.Preset          `json:"formations"`
	Backpack            assets.BackpackArchive       `json:"backpack"`
}

type accountFarmExport struct {
	ID       string                     `json:"id"`
	Revision string                     `json:"revision"`
	Plots    map[string]accountFarmCrop `json:"plots"`
}

type accountFarmCrop struct {
	Planter string    `json:"planter,omitempty"`
	ReadyAt time.Time `json:"ready_at"`
}

// ExportAccountData is the game's projection of one account within the
// platform's export transaction.
func ExportAccountData(ctx context.Context, tx *sql.Tx, account string) (json.RawMessage, error) {
	var archive accountGameExport
	rows, bytes := 100_000, 32<<20
	player, err := readPlayerSave(ctx, tx, account)
	switch {
	case err == nil:
		savedWorlds, err := exportAccountWorlds(ctx, tx, account, &rows, &bytes)
		if err != nil {
			return nil, fmt.Errorf("export player worlds: %w", err)
		}
		cursors, err := quests.ReadCursors(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export quest progress: %w", err)
		}
		questCursors := make([]quests.Cursor, 0, len(cursors))
		for _, key := range slices.Sorted(maps.Keys(cursors)) {
			questCursors = append(questCursors, cursors[key])
		}
		deliveries, err := quests.ReadItemDeliveries(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export quest item deliveries: %w", err)
		}
		player.Health = nil // The archive preserves vitals for the entire roster below.
		archive.PlayerSave = &accountPlayerSaveExport{PlayerSave: player, Worlds: savedWorlds, Quests: questCursors, QuestItemDeliveries: deliveries}
		for _, world := range savedWorlds {
			if world.Home && world.ID == player.resumeHomeWorldID {
				archive.PlayerSave.ResumeHomeMap = world.Mode
				break
			}
		}
		archive.PlayerSave.Backpack, err = assets.ExportBackpack(ctx, tx, player.ProtagonistID)
		if err != nil {
			return nil, fmt.Errorf("export backpack: %w", err)
		}
		archive.PlayerSave.Stamina, err = stamina.ReadSnapshot(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export player stamina: %w", err)
		}
		archive.PlayerSave.OverflowExperience, err = progression.ReadOverflow(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export overflow experience: %w", err)
		}
		archive.PlayerSave.LevelMilestones, err = progression.ReadLevelMilestones(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export level milestones: %w", err)
		}
		archive.PlayerSave.Formations, err = formations.List(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export formations: %w", err)
		}
		if err := readAccountContinuity(ctx, tx, account, archive.PlayerSave); err != nil {
			return nil, err
		}
		statistics, err := exportGameRows(ctx, tx, account, &rows, &bytes, `SELECT
			event_kind AS event,map_key AS map,source_key AS source,total FROM player_stat_counts
			WHERE account_id=$1 ORDER BY event_kind,map_key,source_key`)
		if err != nil {
			return nil, fmt.Errorf("export player statistics: %w", err)
		}
		if err := json.Unmarshal(statistics, &archive.PlayerSave.Statistics); err != nil {
			return nil, err
		}
		archive.PlayerSave.Profile, err = profile.ExportTx(ctx, tx, account)
		if err != nil {
			return nil, fmt.Errorf("export profile and dungeon lineups: %w", err)
		}
	case !postgres.IsMissing(err):
		return nil, fmt.Errorf("export player save: %w", err)
	}
	archive.ExplorationDrops, err = exportGameRows(ctx, tx, account, &rows, &bytes, `SELECT
		d.id, d.room_id, d.defeat_epoch, d.defeat_tick, d.guard_actor, d.map_key, d.world_id, d.character_id,
		d.position_x, d.position_y, d.position_z, d.space_id, d.item_key,
		d.quantity, d.expires_at, d.claimed_at
		FROM characters c JOIN exploration_drops d ON d.character_id = c.id
		WHERE c.account_id = $1 ORDER BY d.id`)
	if err != nil {
		return nil, fmt.Errorf("export exploration drops: %w", err)
	}
	archive.CollectionReceipts, err = exportGameRows(ctx, tx, account, &rows, &bytes, `SELECT
		r.id, r.world_id, r.map_key, r.character_id, r.node_key, r.generation, r.item_key,
		r.quantity, r.level_after, r.experience_after, r.claimed_at, r.available_at
		FROM characters c JOIN exploration_collection_receipts r ON r.character_id = c.id
		WHERE c.account_id = $1 ORDER BY r.id`)
	if err != nil {
		return nil, fmt.Errorf("export exploration collection receipts: %w", err)
	}
	archive.FarmActions, err = exportGameRows(ctx, tx, account, &rows, &bytes, `SELECT
		a.id, a.world_id, a.character_id, a.operation, a.plot, a.revision::text AS revision, a.delivered_at
		FROM characters c JOIN farm_actions a ON a.character_id = c.id
		WHERE c.account_id = $1 ORDER BY a.id`)
	if err != nil {
		return nil, fmt.Errorf("export farm actions: %w", err)
	}
	archive.FarmWorld, err = exportOwnedFarm(ctx, tx, account)
	if err != nil {
		return nil, fmt.Errorf("export farm world: %w", err)
	}
	return json.Marshal(archive)
}

func readAccountContinuity(ctx context.Context, tx *sql.Tx, account string, archive *accountPlayerSaveExport) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.id,v.health,b.experience FROM characters c
		LEFT JOIN player_character_vitals v ON c.id=v.character_id LEFT JOIN player_character_affinity b ON c.id=b.character_id
		WHERE c.account_id=$1 AND (v.health IS NOT NULL OR b.experience IS NOT NULL)`, account)
	if err != nil {
		return err
	}
	defer rows.Close()
	archive.Vitals = make(map[string]int32)
	archive.AffinityExperience = make(map[string]int64)
	for rows.Next() {
		var character string
		var health sql.NullInt32
		var affinity sql.NullInt64
		if err := rows.Scan(&character, &health, &affinity); err != nil {
			return err
		}
		if health.Valid {
			archive.Vitals[character] = health.Int32
		}
		if affinity.Valid {
			archive.AffinityExperience[character] = affinity.Int64
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	archive.Objectives, err = objectives.ReadTallies(ctx, tx, account)
	return err
}

func exportGameRows(ctx context.Context, tx *sql.Tx, account string, remainingRows, remainingBytes *int,
	query string) (json.RawMessage, error) {
	var count int
	var payload []byte
	err := tx.QueryRowContext(ctx, `SELECT entry_count,
		CASE WHEN entry_count <= $2 AND octet_length(data::text) <= $3 THEN data END
		FROM (SELECT count(*) AS entry_count, COALESCE(json_agg(entry), '[]'::json) AS data
			FROM (`+query+` LIMIT $2::bigint + 1) entry) encoded`,
		account, *remainingRows, *remainingBytes).Scan(&count, &payload)
	if err != nil {
		return nil, err
	}
	if payload == nil {
		return nil, identity.ErrAccountExportTooLarge
	}
	*remainingRows -= count
	*remainingBytes -= len(payload)
	return payload, nil
}

func exportOwnedFarm(ctx context.Context, tx *sql.Tx, account string) (*accountFarmExport, error) {
	saved, err := worlds.ReadOwned(ctx, tx, account, farm.Mode, false)
	if postgres.IsMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	state, err := farm.Load(saved.Data)
	if err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE account_id = $1`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	owned := make(map[string]struct{})
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		owned[id] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	world := accountFarmExport{ID: saved.ID, Revision: strconv.FormatUint(saved.Revision, 10),
		Plots: make(map[string]accountFarmCrop, len(state.Plots))}
	for plot, crop := range state.Plots {
		entry := accountFarmCrop{ReadyAt: crop.ReadyAt.UTC()}
		if _, ok := owned[crop.Planter]; ok {
			entry.Planter = crop.Planter
		}
		world.Plots[plot] = entry
	}
	return &world, nil
}

// PurgeAccountData removes the account's crops from other players' farms
// before the platform deletes its characters and owned worlds.
func PurgeAccountData(ctx context.Context, tx *sql.Tx, account string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM character_growth_actions WHERE account_id = $1`, account); err != nil {
		return err
	}
	// Planting records are created in the same transaction as the plots.
	// The platform already holds the departing character locks, fencing new
	// plantings. Recheck ownership in locked worlds because other players
	// can still update their farms while the deletion runs.
	rows, err := tx.QueryContext(ctx, `WITH departing AS MATERIALIZED (
		SELECT id FROM characters WHERE account_id = $1
	), affected AS (
		SELECT DISTINCT a.world_id FROM departing c
		JOIN farm_actions a ON a.character_id = c.id
		JOIN world_states w ON w.id = a.world_id
		WHERE a.operation = 'plant' AND w.mode_key = $2 AND w.owner_id <> $1
			AND w.state_data->'plots'->a.plot->>'planter' = c.id
	), locked AS MATERIALIZED (
		SELECT w.id, w.revision, w.state_data FROM world_states w JOIN affected a ON a.world_id = w.id
		ORDER BY w.id FOR UPDATE OF w
	), removed AS (
		SELECT w.id, array_agg(p.plot) AS plot_keys FROM locked w
		CROSS JOIN LATERAL jsonb_each(w.state_data->'plots') AS p(plot, crop)
		JOIN departing c ON c.id = p.crop->>'planter'
		GROUP BY w.id
	)
	SELECT w.id, w.revision, jsonb_set(w.state_data, '{plots}', (w.state_data->'plots') - r.plot_keys)
	FROM locked w JOIN removed r ON w.id = r.id ORDER BY w.id`, account, farm.Mode)
	if err != nil {
		return err
	}
	defer rows.Close()
	var changes []worlds.Change
	for rows.Next() {
		var change worlds.Change
		var data []byte
		if err := rows.Scan(&change.ID, &change.Revision, &data); err != nil {
			return err
		}
		change.Data = data
		changes = append(changes, change)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return worlds.StateError(worlds.SaveBatchTx(ctx, tx, changes))
}
