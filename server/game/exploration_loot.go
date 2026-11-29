package game

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const (
	lootLifetime = exploration.LootLifetime
	pickupRange  = 1_500
	xpPerLevel   = 100
	xpLimit      = 1_000_000_000_000
)

type Loot struct {
	ID         string            `json:"id"`
	Position   exploration.Point `json:"position"`
	Item       backend.ItemStack `json:"item"`
	Experience int64             `json:"experience"`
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
	Progress ExplorationProgress  `json:"progress"`
	Drops    []Loot               `json:"drops"`
	Nodes    []CollectionNodeView `json:"nodes"`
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
		(id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, experience, expires_at, world_id,
		defeat_epoch, defeat_tick, guard_actor) VALUES `)
	args := make([]any, 0, 14*len(drops))
	for i, d := range drops {
		if i != 0 {
			query.WriteByte(',')
		}
		start := len(args) + 1
		fmt.Fprintf(&query, "($%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,$%d,NULLIF($%d,''),$%d::numeric,$%d::numeric,$%d)",
			start, start+1, start+2, start+3, start+4, start+5, start+6, start+7, start+8, start+9, start+10,
			start+11, start+12, start+13)
		args = append(args, d.ID, d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
			d.Experience, dropExpiry(d.expiresAt), d.worldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor)
	}
	return query.String(), args
}

func dropExpiry(expiry time.Time) any {
	if expiry.IsZero() {
		return nil
	}
	return expiry.Truncate(time.Microsecond)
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
		if state := backend.SQLState(err); state != "23505" && state != "23503" {
			return err
		}
	}
	_, err := backend.InTx(ctx, s.Store, func(tx *sql.Tx) (struct{}, error) {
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
				AND item_key = $6 AND quantity = $7 AND experience = $8 AND expires_at IS NOT DISTINCT FROM $9
				AND world_id IS NOT DISTINCT FROM NULLIF($11,'') AND defeat_epoch = $12::numeric AND defeat_tick = $13::numeric
				AND guard_actor = $14 FROM exploration_drops WHERE id = $10`,
				d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity, d.Experience,
				dropExpiry(d.expiresAt), d.ID, d.worldID, strconv.FormatUint(d.RoomEpoch, 10), strconv.FormatUint(uint64(d.DefeatTick), 10), d.GuardActor).Scan(&same)
			if err != nil {
				return err
			}
			if !same {
				return backend.ErrConflict
			}
		}
	}
	return nil
}

func readProgress(character backend.Character) (ExplorationProgress, error) {
	var data struct {
		Experience int64 `json:"experience"`
	}
	err := json.Unmarshal(character.Save.Data, &data)
	if err != nil || data.Experience < 0 || data.Experience > xpLimit {
		return ExplorationProgress{}, backend.ErrInvalid
	}
	return ExplorationProgress{Level: CharacterLevel(character), Experience: data.Experience}, nil
}

// An expired room can no longer be revisited. Its owner-only drops can still
// be picked up at the same coordinates in another instance of the same world
// and map. Public maps have no world ID.
// The directory covers clustered rooms, and localLive also covers standalone rooms.
type lootLocation struct {
	room, mapKey, worldID string
	member                backend.MemberRoom
	localLive             func(string) bool
}

const lootSourceFilter = `d.world_id IS NOT DISTINCT FROM NULLIF($3,'') AND
	(d.room_id = $1 OR (d.map_key <> '' AND d.map_key = $2 AND NOT EXISTS (
		SELECT 1 FROM hosted_rooms h WHERE h.id = d.room_id)))`

func (l lootLocation) permits(source string) bool {
	return source == l.room || (l.localLive != nil && !l.localLive(source))
}

func (s *Service) nearbyLoot(ctx context.Context, place lootLocation, character backend.Character, actor netcode.ActorState, grid netcode.RecordGrid) (ExplorationStatus, error) {
	progress, err := readProgress(character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	const columns = "d.room_id, d.id, d.position_x, d.position_z, d.item_key, d.quantity, d.experience, d.defeat_epoch::text, d.defeat_tick::text, d.guard_actor"
	result := ExplorationStatus{Progress: progress, Drops: []Loot{}, Nodes: []CollectionNodeView{}}
	// Each expedition map is a separate room; its authored loot is in space 0.
	if actor.Space != 0 {
		return result, nil
	}
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := s.Store.DB().QueryContext(ctx, `SELECT `+columns+` FROM exploration_drops d WHERE d.character_id = $4 AND `+lootSourceFilter+`
		AND claimed_at IS NULL AND (expires_at IS NULL OR expires_at > statement_timestamp())
		AND position_x BETWEEN $5 AND $6 AND position_z BETWEEN $7 AND $8 ORDER BY id`,
		place.room, place.mapKey, place.worldID, character.ID, minX, maxX, minZ, maxZ)
	if err != nil {
		return ExplorationStatus{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var drop Loot
		if err := rows.Scan(&drop.SourceRoom, &drop.ID, &drop.Position.X, &drop.Position.Z, &drop.Item.Key, &drop.Item.Quantity,
			&drop.Experience, &drop.RoomEpoch, &drop.DefeatTick, &drop.GuardActor); err != nil {
			return ExplorationStatus{}, err
		}
		if place.permits(drop.SourceRoom) {
			result.Drops = append(result.Drops, drop)
		}
	}
	return result, rows.Err()
}

func (s *Service) pickUp(ctx context.Context, place lootLocation, caller backend.Identity, character, dropID string, actor netcode.ActorState, grid netcode.RecordGrid) (PickupReceipt, error) {
	var reachable func(netcode.ActorState, exploration.Point) bool
	if layout := s.Layouts[place.mapKey]; layout != nil {
		var err error
		reachable, err = s.interactionReachability(ctx, layout, place.member)
		if err != nil {
			return PickupReceipt{}, err
		}
	}
	return backend.InTx(ctx, s.Store, func(tx *sql.Tx) (PickupReceipt, error) {
		profile, err := s.lockLootMember(ctx, tx, place, caller, character)
		if err != nil {
			return PickupReceipt{}, err
		}
		return claimNearbyLoot(ctx, tx, place, profile, dropID, actor, grid, reachable)
	})
}

func (s *Service) lockLootMember(ctx context.Context, tx *sql.Tx, place lootLocation, caller backend.Identity, character string) (backend.Character, error) {
	if place.worldID != "" {
		if s.Rooms == nil || place.member.Room.WorldID != place.worldID {
			return backend.Character{}, backend.ErrForbidden
		}
		if err := s.Rooms.FencePersonalAction(ctx, tx, place.member, caller, character); err != nil {
			return backend.Character{}, err
		}
	} else if s.Rooms != nil {
		return s.Rooms.LockPublicMemberCharacter(ctx, tx, place.member, caller, character)
	}
	return lockLootCharacter(ctx, tx, caller.ID, character)
}

func claimNearbyLoot(ctx context.Context, tx *sql.Tx, place lootLocation, profile backend.Character, dropID string, actor netcode.ActorState,
	grid netcode.RecordGrid, reachable func(netcode.ActorState, exploration.Point) bool) (PickupReceipt, error) {
	return claimLoot(ctx, tx, place, profile, dropID, func(drop Loot) bool {
		return combat.ReadView(actor).GetHealth() > 0 && inPickupRange(actor, drop.Position, grid) &&
			(reachable == nil || reachable(actor, drop.Position))
	})
}

func lockLootCharacter(ctx context.Context, tx *sql.Tx, account, character string) (backend.Character, error) {
	return backend.ScanCharacter(tx.QueryRowContext(ctx, `SELECT `+backend.CharacterColumns+` FROM characters
			WHERE id = $1 AND account_id = $2 FOR UPDATE`, character, account))
}

func inPickupRange(actor netcode.ActorState, target exploration.Point, grid netcode.RecordGrid) bool {
	return grid.InView(actor, 0, target.X, target.Z) && exploration.WithinRadius(target, actor, pickupRange)
}

func claimLoot(ctx context.Context, tx *sql.Tx, place lootLocation, profile backend.Character, dropID string, verify func(Loot) bool) (PickupReceipt, error) {
	progress, err := readProgress(profile)
	if err != nil {
		return PickupReceipt{}, err
	}
	receipt := PickupReceipt{Loot: Loot{ID: dropID}, Progress: progress}
	var claimed, expired bool
	err = tx.QueryRowContext(ctx, `SELECT d.room_id, position_x, position_z, item_key, quantity, experience,
			defeat_epoch::text, defeat_tick::text, guard_actor, claimed_at IS NOT NULL,
			COALESCE(expires_at <= statement_timestamp(),false) FROM exploration_drops d WHERE d.id = $5 AND d.character_id = $4 AND `+lootSourceFilter+` FOR UPDATE`,
		place.room, place.mapKey, place.worldID, profile.ID, dropID).Scan(&receipt.SourceRoom, &receipt.Position.X, &receipt.Position.Z,
		&receipt.Item.Key, &receipt.Item.Quantity, &receipt.Experience, &receipt.RoomEpoch, &receipt.DefeatTick, &receipt.GuardActor, &claimed, &expired)
	if backend.IsMissing(err) || (err == nil && !place.permits(receipt.SourceRoom)) {
		return PickupReceipt{}, backend.ErrNotFound
	}
	if err != nil || claimed {
		return receipt, err
	}
	if expired || !verify(receipt.Loot) {
		return PickupReceipt{}, errInteractionOutOfRange
	}
	return settlePickup(ctx, tx, profile, receipt)
}

func settlePickup(ctx context.Context, tx *sql.Tx, character backend.Character, receipt PickupReceipt) (PickupReceipt, error) {
	progress, err := awardExplorationItem(ctx, tx, character, "loot", receipt.Loot, receipt.Progress)
	if err != nil {
		return PickupReceipt{}, err
	}
	receipt.Progress = progress
	_, err = tx.ExecContext(ctx, `UPDATE exploration_drops SET claimed_at = statement_timestamp() WHERE id = $1`, receipt.ID)
	return receipt, err
}

func awardExplorationItem(ctx context.Context, tx *sql.Tx, character backend.Character, source string, loot Loot,
	progress ExplorationProgress) (ExplorationProgress, error) {
	if loot.Experience != 0 {
		var err error
		if progress, err = awardExplorationExperience(ctx, tx, character, loot.Experience, progress); err != nil {
			return ExplorationProgress{}, err
		}
	}
	if err := assets.AddItem(ctx, tx, character.ID, loot.Item); err != nil {
		return ExplorationProgress{}, err
	}
	return progress, assets.RecordItemChange(ctx, tx, character.ID, source, loot.ID, loot.Item)
}

func awardExplorationExperience(ctx context.Context, tx *sql.Tx, character backend.Character, experience int64,
	progress ExplorationProgress) (ExplorationProgress, error) {
	total := min(xpLimit, progress.Experience+experience)
	progress.Level = min(10_000, progress.Level+int(total/xpPerLevel-progress.Experience/xpPerLevel))
	progress.Experience = total
	var encoded map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &encoded); err != nil {
		return ExplorationProgress{}, err
	}
	encoded["level"] = json.RawMessage(fmt.Sprint(progress.Level))
	encoded["experience"] = json.RawMessage(fmt.Sprint(progress.Experience))
	data, err := json.Marshal(encoded)
	if err != nil {
		return ExplorationProgress{}, err
	}
	save, err := backend.EncodeSave(data)
	if err != nil {
		return ExplorationProgress{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE characters SET save_data = $1, save_version = save_version+1 WHERE id = $2`, save, character.ID)
	return progress, err
}
