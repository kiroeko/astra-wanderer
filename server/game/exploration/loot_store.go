package exploration

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

type lootReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

var ErrLootExpired = &httpapi.HTTPError{Status: http.StatusGone, Code: "loot_expired", Message: "the ground loot has expired"}

type Loot struct {
	ID         string           `json:"id"`
	Position   Point            `json:"position"`
	Height     int32            `json:"height,omitempty"`
	Space      uint32           `json:"space,omitempty"`
	Item       assets.ItemStack `json:"item"`
	SourceRoom string           `json:"source_room,omitempty"`
	RoomEpoch  uint64           `json:"room_epoch,omitempty"`
	DefeatTick netcode.Tick     `json:"defeat_tick,omitempty"`
	GuardActor netcode.ActorID  `json:"guard_actor,omitempty"`
}

type PendingDrop struct {
	Loot
	Room, Map, Character string
	WorldID              string
	ExpiresAt            time.Time
}

type ExplorationProgress struct {
	Level      int   `json:"level"`
	Experience int64 `json:"experience"`
}

type PickupReceipt struct {
	Loot
	Progress ExplorationProgress `json:"progress"`
}

// Bound each statement's packet size independently of the number of drops per tick.
const MaxDropInsertRows = 128

func dropInsert(drops []PendingDrop) (string, []any) {
	var query strings.Builder
	query.WriteString(`INSERT INTO exploration_drops
		(id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, expires_at, world_id,
		defeat_epoch, defeat_tick, guard_actor, position_y, space_id) VALUES `)
	args := make([]any, 0, 15*len(drops))
	for i, d := range drops {
		if i != 0 {
			query.WriteByte(',')
		}
		start := len(args) + 1
		fmt.Fprintf(&query, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,NULLIF($%d,''),$%d::numeric,$%d::numeric,$%d,$%d,$%d)",
			start, start+1, start+2, start+3, start+4, start+5, start+6, start+7, start+8, start+9,
			start+10, start+11, start+12, start+13, start+14)
		args = append(args, d.ID, d.Room, d.Map, d.Character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
			dropExpiry(d.ExpiresAt), d.WorldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor,
			d.Height, d.Space)
	}
	return query.String(), args
}

func dropExpiry(expiry time.Time) any {
	if expiry.IsZero() {
		return nil
	}
	return expiry.Truncate(time.Microsecond)
}

// PruneDrops removes expired ground objects; claimed rows remain receipts.
func PruneDrops(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, `WITH expired AS (
		SELECT id FROM exploration_drops WHERE claimed_at IS NULL AND expires_at<=statement_timestamp()
		ORDER BY expires_at,id LIMIT 4096 FOR UPDATE SKIP LOCKED
	) DELETE FROM exploration_drops d USING expired e WHERE d.id=e.id`)
	return err
}

func StageDrops(ctx context.Context, db *sql.DB, drops []PendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	drops = slices.Clone(drops)
	slices.SortFunc(drops, func(a, b PendingDrop) int { return cmp.Compare(a.ID, b.ID) })
	if len(drops) <= MaxDropInsertRows {
		query, args := dropInsert(drops)
		// PostgreSQL commits this entire statement before returning. A duplicate
		// rejects the entire insert, so the replay path starts with zero new rows.
		_, err := db.ExecContext(ctx, query, args...)
		if state := postgres.SQLState(err); state != "23505" && state != "23503" {
			return err
		}
	}
	_, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		worldIDs := make([]string, 0, len(drops))
		for _, drop := range drops {
			if drop.WorldID != "" {
				worldIDs = append(worldIDs, drop.WorldID)
			}
		}
		if len(worldIDs) > 0 {
			worlds, err := tx.QueryContext(ctx, `SELECT id FROM world_states
				WHERE id = ANY($1::varchar[]) ORDER BY id FOR KEY SHARE`, worldIDs)
			if err != nil {
				return struct{}{}, err
			}
			defer worlds.Close()
			live := make(map[string]bool)
			for worlds.Next() {
				var id string
				if err := worlds.Scan(&id); err != nil {
					return struct{}{}, err
				}
				live[id] = true
			}
			if err := worlds.Err(); err != nil {
				return struct{}{}, err
			}
			if err := worlds.Close(); err != nil {
				return struct{}{}, err
			}
			drops = slices.DeleteFunc(drops, func(drop PendingDrop) bool {
				return drop.WorldID != "" && !live[drop.WorldID]
			})
		}
		// Journal entries can outlive a recipient. Preserve the remaining
		// players' drops and fence concurrent deletion until they are written.
		recipients := make([]string, len(drops))
		for i, drop := range drops {
			recipients[i] = drop.Character
		}
		live, err := characters.ExistingIDsTx(ctx, tx, recipients)
		if err != nil {
			return struct{}{}, err
		}
		drops = slices.DeleteFunc(drops, func(drop PendingDrop) bool { return !live[drop.Character] })
		return struct{}{}, InsertDropBatchTx(ctx, tx, drops)
	})
	return err
}

func InsertDropBatchTx(ctx context.Context, tx *sql.Tx, drops []PendingDrop) error {
	for part := range slices.Chunk(drops, MaxDropInsertRows) {
		query, args := dropInsert(part)
		// A retry can contain both new IDs and the exact committed drop rows.
		result, err := tx.ExecContext(ctx, query+" ON CONFLICT (id) DO NOTHING", args...)
		if err != nil {
			return err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == int64(len(part)) {
			continue
		}
		for _, d := range part {
			var same bool
			err := tx.QueryRowContext(ctx, `SELECT room_id = $1 AND map_key = $2 AND character_id = $3 AND position_x = $4 AND position_z = $5
				AND item_key = $6 AND quantity = $7 AND expires_at = $8
				AND world_id IS NOT DISTINCT FROM NULLIF($10,'') AND defeat_epoch = $11::numeric AND defeat_tick = $12::numeric
				AND guard_actor = $13 AND position_y = $14 AND space_id = $15 FROM exploration_drops WHERE id = $9`,
				d.Room, d.Map, d.Character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
				dropExpiry(d.ExpiresAt), d.ID, d.WorldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor,
				d.Height, d.Space).Scan(&same)
			if err != nil {
				return err
			}
			if !same {
				return postgres.ErrConflict
			}
		}
	}
	return nil
}

const lootSourceFilter = `d.map_key=$2 AND d.character_id=$4 AND
	(d.world_id=NULLIF($3,'') OR ($3='' AND d.world_id IS NULL AND d.room_id=$1 AND d.defeat_epoch=$5::numeric))`

type LootScope struct {
	Room, Map, World string
	Epoch            uint64
}

func VisibleDrops(ctx context.Context, db lootReader, scope LootScope, character string, layout *Layout, actor netcode.ActorState, grid netcode.RecordGrid) ([]Loot, error) {
	const columns = "d.room_id, d.id, d.position_x, d.position_z, d.item_key, d.quantity, d.defeat_epoch::text, d.defeat_tick::text, d.guard_actor, d.position_y, d.space_id"
	result := make([]Loot, 0)
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := db.QueryContext(ctx, `SELECT `+columns+` FROM exploration_drops d WHERE `+lootSourceFilter+`
		AND claimed_at IS NULL AND expires_at > statement_timestamp()
		AND position_x BETWEEN $6 AND $7 AND position_z BETWEEN $8 AND $9 AND space_id=$10 ORDER BY id`,
		scope.Room, scope.Map, scope.World, character, strconv.FormatUint(scope.Epoch, 10), minX, maxX, minZ, maxZ, actor.Space)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var drop Loot
		if err := rows.Scan(&drop.SourceRoom, &drop.ID, &drop.Position.X, &drop.Position.Z, &drop.Item.Key, &drop.Item.Quantity,
			&drop.RoomEpoch, &drop.DefeatTick, &drop.GuardActor, &drop.Height, &drop.Space); err != nil {
			return nil, err
		}
		if !layout.InHeightView(actor, spatial.Point{X: drop.Position.X, Y: drop.Height, Z: drop.Position.Z}) {
			continue
		}
		result = append(result, drop)
	}
	return result, rows.Err()
}

func ClaimDropTx(ctx context.Context, tx *sql.Tx, scope LootScope, character, dropID string, progress func() (ExplorationProgress, error)) (PickupReceipt, error) {
	receipt := PickupReceipt{Loot: Loot{ID: dropID}}
	var claimed bool
	var expiresAt time.Time
	err := tx.QueryRowContext(ctx, `SELECT d.room_id, position_x, position_z, item_key, quantity,
			defeat_epoch::text, defeat_tick::text, guard_actor, position_y, space_id, claimed_at IS NOT NULL,
			expires_at, COALESCE(level_after,0), COALESCE(experience_after,0)
			FROM exploration_drops d WHERE d.id = $6 AND `+lootSourceFilter+` FOR UPDATE`,
		scope.Room, scope.Map, scope.World, character, strconv.FormatUint(scope.Epoch, 10), dropID).Scan(&receipt.SourceRoom, &receipt.Position.X, &receipt.Position.Z,
		&receipt.Item.Key, &receipt.Item.Quantity, &receipt.RoomEpoch, &receipt.DefeatTick, &receipt.GuardActor,
		&receipt.Height, &receipt.Space, &claimed, &expiresAt, &receipt.Progress.Level, &receipt.Progress.Experience)
	if postgres.IsMissing(err) {
		return PickupReceipt{}, postgres.ErrNotFound
	}
	if err != nil || claimed {
		return receipt, err
	}
	var now time.Time
	if err := tx.QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&now); err != nil {
		return PickupReceipt{}, err
	}
	if !now.Before(expiresAt) {
		return PickupReceipt{}, ErrLootExpired
	}
	receipt.Progress, err = progress()
	if err != nil {
		return PickupReceipt{}, err
	}
	return settlePickup(ctx, tx, character, receipt)
}

func settlePickup(ctx context.Context, tx *sql.Tx, character string, receipt PickupReceipt) (PickupReceipt, error) {
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return PickupReceipt{}, err
	}
	if err := writer.CreditReward(ctx, assets.GoldCurrency, "loot", receipt.ID, nil, receipt.Item); err != nil {
		return PickupReceipt{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE exploration_drops SET claimed_at=statement_timestamp(),
		level_after=$2,experience_after=$3 WHERE id=$1`, receipt.ID, receipt.Progress.Level, receipt.Progress.Experience)
	return receipt, err
}

func (layout *Layout) InHeightView(actor netcode.ActorState, point spatial.Point) bool {
	return layout == nil || layout.Spatial == nil || layout.Spatial.Network.Includes(
		spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, point)
}

func InsertEligibleDropsTx(ctx context.Context, tx *sql.Tx, drops []PendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	recipients := make([]string, 0, len(drops))
	for _, drop := range drops {
		recipients = append(recipients, drop.Character)
	}
	// Deletion holds the departing character's write lock before cleaning
	// worlds. Exclude its committed tombstone before acquiring recipient locks.
	rows, err := tx.QueryContext(ctx, `SELECT c.id FROM characters c JOIN accounts a ON a.id = c.account_id
		WHERE c.id = ANY($1::varchar[]) AND a.deletion_requested_at IS NULL ORDER BY c.id FOR KEY SHARE OF c`, recipients)
	if err != nil {
		return err
	}
	defer rows.Close()
	active := make(map[string]bool, len(drops))
	for rows.Next() {
		var character string
		if err := rows.Scan(&character); err != nil {
			return err
		}
		active[character] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	eligible := make([]PendingDrop, 0, len(drops))
	for _, drop := range drops {
		if active[drop.Character] {
			eligible = append(eligible, drop)
		}
	}
	slices.SortFunc(eligible, func(a, b PendingDrop) int { return cmp.Compare(a.ID, b.ID) })
	return InsertDropBatchTx(ctx, tx, eligible)
}
