package game

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const (
	lootLifetime = exploration.LootLifetime
	pickupRange  = 1_500
)

type Loot struct {
	ID         string            `json:"id"`
	Position   exploration.Point `json:"position"`
	Height     int32             `json:"height,omitempty"`
	Space      uint32            `json:"space,omitempty"`
	Item       assets.ItemStack  `json:"item"`
	SourceRoom string            `json:"source_room,omitempty"`
	RoomEpoch  uint64            `json:"room_epoch,omitempty"`
	DefeatTick netcode.Tick      `json:"defeat_tick,omitempty"`
	GuardActor netcode.ActorID   `json:"guard_actor,omitempty"`
}

type pendingDrop struct {
	Loot
	room, mapKey, character string
	worldID                 string
	expiresAt               time.Time
}

type ExplorationProgress struct {
	Level      int   `json:"level"`
	Experience int64 `json:"experience"`
}

type ExplorationStatus struct {
	Progress    ExplorationProgress     `json:"progress"`
	Drops       []Loot                  `json:"drops"`
	Nodes       []CollectionNodeView    `json:"nodes"`
	Home        *HomeDecorations        `json:"home,omitempty"`
	Dungeon     *DungeonCompletionView  `json:"dungeon,omitempty"`
	DungeonRun  *combat.DungeonProgress `json:"dungeon_run,omitempty"`
	BossRewards []BossRewardStation     `json:"boss_rewards,omitempty"`
}

type PickupReceipt struct {
	Loot
	Progress ExplorationProgress `json:"progress"`
}

// Bound each statement's packet size independently of the number of drops per tick.
const dropRowsPerInsert = 128

func dropInsert(drops []pendingDrop) (string, []any) {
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
		args = append(args, d.ID, d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
			dropExpiry(d.expiresAt), d.worldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor,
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

// PruneExpiredLoot removes only unclaimed ground objects in bounded batches.
// Claimed rows are receipts and remain available for retries and auditing.
func (s *Service) PruneExpiredLoot(ctx context.Context) error {
	_, err := s.Store.DB().ExecContext(ctx, `WITH expired AS (
		SELECT id FROM exploration_drops WHERE claimed_at IS NULL AND expires_at<=statement_timestamp()
		ORDER BY expires_at,id LIMIT 4096 FOR UPDATE SKIP LOCKED
	) DELETE FROM exploration_drops d USING expired e WHERE d.id=e.id`)
	if err != nil {
		return err
	}
	return s.pruneBossRewards(ctx)
}

func (s *Service) stageDrops(ctx context.Context, drops []pendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	drops = slices.Clone(drops)
	slices.SortFunc(drops, func(a, b pendingDrop) int { return cmp.Compare(a.ID, b.ID) })
	if len(drops) <= dropRowsPerInsert {
		query, args := dropInsert(drops)
		// PostgreSQL commits this entire statement before returning. A duplicate
		// rejects the entire insert, so the replay path starts with zero new rows.
		_, err := s.Store.DB().ExecContext(ctx, query, args...)
		if state := postgres.SQLState(err); state != "23505" && state != "23503" {
			return err
		}
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		// Journal entries may outlive deleted accounts. Skip those recipients
		// without dropping surviving players' rewards from the same batch.
		recipients := make([]string, len(drops))
		for i, drop := range drops {
			recipients[i] = drop.character
		}
		rows, err := tx.QueryContext(ctx, `SELECT id FROM deleted_characters WHERE id = ANY($1::varchar[])`, recipients)
		if err != nil {
			return struct{}{}, err
		}
		deleted := make(map[string]struct{})
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return struct{}{}, err
			}
			deleted[id] = struct{}{}
		}
		if err := rows.Err(); err != nil {
			return struct{}{}, err
		}
		drops = slices.DeleteFunc(drops, func(drop pendingDrop) bool {
			_, removed := deleted[drop.character]
			return removed
		})
		if err := rows.Close(); err != nil {
			return struct{}{}, err
		}
		worldIDs := make([]string, 0, len(drops))
		for _, drop := range drops {
			if drop.worldID != "" {
				worldIDs = append(worldIDs, drop.worldID)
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
			drops = slices.DeleteFunc(drops, func(drop pendingDrop) bool {
				return drop.worldID != "" && !live[drop.worldID]
			})
		}
		return struct{}{}, insertDropBatchTx(ctx, tx, drops)
	})
	return err
}

func insertDropBatchTx(ctx context.Context, tx *sql.Tx, drops []pendingDrop) error {
	for part := range slices.Chunk(drops, dropRowsPerInsert) {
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
				d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
				dropExpiry(d.expiresAt), d.ID, d.worldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor,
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

func readProgress(character characters.Profile) (ExplorationProgress, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return ExplorationProgress{}, postgres.ErrInvalid
	}
	return ExplorationProgress{Level: saved.level(), Experience: saved.Experience}, nil
}

// Loot stays in the instance that produced it. Reconnecting or coming back
// to that still-running instance keeps the same room and epoch.
type lootLocation struct {
	room, mapKey, worldID string
	epoch                 uint64
	member                RoomObservation
	seat                  ExplorationSeat
}

const lootSourceFilter = `d.room_id=$1 AND d.map_key=$2 AND d.world_id IS NOT DISTINCT FROM NULLIF($3,'')
	AND d.character_id=$4 AND d.defeat_epoch=$5::numeric`

func (s *Service) nearbyLoot(ctx context.Context, place lootLocation, character characters.Profile, actor netcode.ActorState, grid netcode.RecordGrid) (ExplorationStatus, error) {
	progress, err := readProgress(character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	const columns = "d.room_id, d.id, d.position_x, d.position_z, d.item_key, d.quantity, d.defeat_epoch::text, d.defeat_tick::text, d.guard_actor, d.position_y, d.space_id"
	result := ExplorationStatus{Progress: progress, Drops: []Loot{}, Nodes: []CollectionNodeView{}}
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT `+columns+` FROM exploration_drops d WHERE `+lootSourceFilter+`
		AND claimed_at IS NULL AND expires_at > statement_timestamp()
		AND position_x BETWEEN $6 AND $7 AND position_z BETWEEN $8 AND $9 AND space_id=$10 ORDER BY id`,
		place.room, place.mapKey, place.worldID, character.ID, strconv.FormatUint(place.epoch, 10), minX, maxX, minZ, maxZ, actor.Space)
	if err != nil {
		return ExplorationStatus{}, err
	}
	defer rows.Close()
	layout := s.layouts[place.mapKey]
	for rows.Next() {
		var drop Loot
		if err := rows.Scan(&drop.SourceRoom, &drop.ID, &drop.Position.X, &drop.Position.Z, &drop.Item.Key, &drop.Item.Quantity,
			&drop.RoomEpoch, &drop.DefeatTick, &drop.GuardActor, &drop.Height, &drop.Space); err != nil {
			return ExplorationStatus{}, err
		}
		if !withinExplorationHeightView(layout, actor, spatial.Point{X: drop.Position.X, Y: drop.Height, Z: drop.Position.Z}) {
			continue
		}
		result.Drops = append(result.Drops, drop)
	}
	return result, rows.Err()
}

func (s *Service) pickUp(ctx context.Context, place lootLocation, dropID string, actor netcode.ActorState, grid netcode.RecordGrid) (PickupReceipt, error) {
	if place.seat == nil {
		return PickupReceipt{}, identity.ErrForbidden
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (PickupReceipt, error) {
		profile, err := place.seat.LockCharacter(ctx, tx)
		if err != nil {
			return PickupReceipt{}, err
		}
		layout := s.layouts[place.mapKey]
		if layout == nil {
			return claimNearbyLoot(ctx, tx, place, profile, dropID, actor, grid, nil)
		}
		reachable, err := interactionReachability(ctx, tx, layout, place.member)
		if err != nil {
			return PickupReceipt{}, err
		}
		if layout.Spatial != nil {
			return claimLoot(ctx, tx, place, profile, dropID, func(drop Loot) bool {
				target := spatial.Point{X: drop.Position.X, Y: drop.Height, Z: drop.Position.Z}
				return drop.Space == actor.Space && withinDungeonPoint(layout, actor, target, pickupRange) && reachable(actor, target)
			})
		}
		return claimNearbyLoot(ctx, tx, place, profile, dropID, actor, grid, func(actor netcode.ActorState, point exploration.Point) bool {
			return reachable(actor, spatial.Point{X: point.X, Z: point.Z})
		})
	})
}

func claimNearbyLoot(ctx context.Context, tx *sql.Tx, place lootLocation, profile characters.Profile, dropID string, actor netcode.ActorState,
	grid netcode.RecordGrid, reachable func(netcode.ActorState, exploration.Point) bool) (PickupReceipt, error) {
	return claimLoot(ctx, tx, place, profile, dropID, func(drop Loot) bool {
		return combat.ReadView(actor).GetHealth() > 0 && inPickupRange(actor, drop.Position, grid) &&
			(reachable == nil || reachable(actor, drop.Position))
	})
}

func inPickupRange(actor netcode.ActorState, target exploration.Point, grid netcode.RecordGrid) bool {
	return grid.InView(actor, 0, target.X, target.Z) && exploration.WithinRadius(target, actor, pickupRange)
}

func claimLoot(ctx context.Context, tx *sql.Tx, place lootLocation, profile characters.Profile, dropID string, verify func(Loot) bool) (PickupReceipt, error) {
	progress, err := readProgress(profile)
	if err != nil {
		return PickupReceipt{}, err
	}
	receipt := PickupReceipt{Loot: Loot{ID: dropID}, Progress: progress}
	var claimed, expired bool
	err = tx.QueryRowContext(ctx, `SELECT d.room_id, position_x, position_z, item_key, quantity,
			defeat_epoch::text, defeat_tick::text, guard_actor, position_y, space_id, claimed_at IS NOT NULL,
			expires_at <= statement_timestamp() FROM exploration_drops d WHERE d.id = $6 AND `+lootSourceFilter+` FOR UPDATE`,
		place.room, place.mapKey, place.worldID, profile.ID, strconv.FormatUint(place.epoch, 10), dropID).Scan(&receipt.SourceRoom, &receipt.Position.X, &receipt.Position.Z,
		&receipt.Item.Key, &receipt.Item.Quantity, &receipt.RoomEpoch, &receipt.DefeatTick, &receipt.GuardActor,
		&receipt.Height, &receipt.Space, &claimed, &expired)
	if postgres.IsMissing(err) {
		return PickupReceipt{}, postgres.ErrNotFound
	}
	if err != nil || claimed {
		return receipt, err
	}
	if expired || !verify(receipt.Loot) {
		return PickupReceipt{}, errInteractionOutOfRange
	}
	return settlePickup(ctx, tx, profile, receipt)
}

func settlePickup(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt PickupReceipt) (PickupReceipt, error) {
	if err := awardExplorationItem(ctx, tx, character.ID, "loot", receipt.ID, receipt.Item); err != nil {
		return PickupReceipt{}, err
	}
	_, err := tx.ExecContext(ctx, `UPDATE exploration_drops SET claimed_at = statement_timestamp() WHERE id = $1`, receipt.ID)
	return receipt, err
}

func awardExplorationItem(ctx context.Context, tx *sql.Tx, character, source, receipt string, item assets.ItemStack) error {
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return err
	}
	return writer.CreditReward(ctx, assets.GoldCurrency, source, receipt, nil, item)
}
