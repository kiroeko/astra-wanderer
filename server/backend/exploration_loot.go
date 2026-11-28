package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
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
	Item       ItemStack         `json:"item"`
	Experience int64             `json:"experience"`
}

type pendingDrop struct {
	Loot
	room, mapKey, character string
	expiresAt               time.Time
}

type ExplorationProgress struct {
	Level      int   `json:"level"`
	Experience int64 `json:"experience"`
}

type ExplorationStatus struct {
	Progress ExplorationProgress `json:"progress"`
	Drops    []Loot              `json:"drops"`
}

type PickupReceipt struct {
	Loot
	Progress ExplorationProgress `json:"progress"`
}

// Bound each statement's packet size independently of the number of drops per tick.
const dropRowsPerInsert = 128

func dropInsert(drops []pendingDrop) (string, []any) {
	const prefix = `INSERT INTO exploration_drops
		(id, room_id, map_key, character_id, position_x, position_z, item_key, quantity, experience, expires_at) VALUES `
	const tuple = "(?,?,?,?,?,?,?,?,?,?)"
	args := make([]any, 0, 10*len(drops))
	for _, d := range drops {
		args = append(args, d.ID, d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
			d.Experience, d.expiresAt.Truncate(time.Microsecond))
	}
	return prefix + strings.Repeat(tuple+",", len(drops)-1) + tuple, args
}

func (s *Store) stageDrops(ctx context.Context, drops []pendingDrop) error {
	if len(drops) == 0 {
		return nil
	}
	if len(drops) <= dropRowsPerInsert {
		query, args := dropInsert(drops)
		// InnoDB commits this entire statement before returning. A duplicate
		// rejects the entire insert, so the replay path starts with zero new rows.
		_, err := s.db.ExecContext(ctx, query, args...)
		if !errors.Is(duplicateRecord(err), ErrConflict) {
			return err
		}
	}
	_, err := withTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		for part := range slices.Chunk(drops, dropRowsPerInsert) {
			query, args := dropInsert(part)
			if len(drops) > dropRowsPerInsert {
				_, err := tx.ExecContext(ctx, query, args...)
				if err == nil {
					continue
				}
				if !errors.Is(duplicateRecord(err), ErrConflict) {
					return struct{}{}, err
				}
			}
			// Replays may mix existing and new keys, including duplicates inside
			// this tick. Lock or insert every row, then verify all immutable values.
			_, err := tx.ExecContext(ctx, query+" ON DUPLICATE KEY UPDATE id = exploration_drops.id", args...)
			if err != nil {
				return struct{}{}, err
			}
			for _, d := range part {
				var same bool
				err := tx.QueryRowContext(ctx, `SELECT room_id = ? AND map_key = ? AND character_id = ? AND position_x = ? AND position_z = ?
					AND item_key = ? AND quantity = ? AND experience = ? AND expires_at = ? FROM exploration_drops WHERE id = ?`,
					d.room, d.mapKey, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity, d.Experience,
					d.expiresAt.Truncate(time.Microsecond), d.ID).Scan(&same)
				if err != nil {
					return struct{}{}, err
				}
				if !same {
					return struct{}{}, ErrConflict
				}
			}
		}
		return struct{}{}, nil
	})
	return err
}

func readProgress(character Character) (ExplorationProgress, error) {
	var data struct {
		Experience int64 `json:"experience"`
	}
	err := json.Unmarshal(character.Save.Data, &data)
	if err != nil || data.Experience < 0 || data.Experience > xpLimit {
		return ExplorationProgress{}, ErrInvalid
	}
	return ExplorationProgress{Level: characterLevel(character), Experience: data.Experience}, nil
}

func within(point exploration.Point, actor netcode.ActorState, radius int32) bool {
	x, z, limit := int64(point.X)-int64(actor.X), int64(point.Z)-int64(actor.Z), int64(radius)
	return x >= -limit && x <= limit && z >= -limit && z <= limit && x*x+z*z <= limit*limit
}

// An expired room can no longer be revisited. Its owner-only drops can still
// be picked up at the same coordinates in another instance of the same map.
// The directory covers clustered rooms, and localLive also covers standalone rooms.
type lootLocation struct {
	room, mapKey string
	localLive    func(string) bool
}

const lootSourceFilter = `(d.room_id = ? OR (d.map_key <> '' AND d.map_key = ? AND NOT EXISTS (
	SELECT 1 FROM hosted_rooms h WHERE h.id = d.room_id)))`

func (l lootLocation) permits(source string) bool {
	return source == l.room || (l.localLive != nil && !l.localLive(source))
}

func (s *Store) nearbyLoot(ctx context.Context, place lootLocation, character Character, actor netcode.ActorState, grid netcode.RecordGrid) (ExplorationStatus, error) {
	progress, err := readProgress(character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	const columns = "d.room_id, d.id, d.position_x, d.position_z, d.item_key, d.quantity, d.experience"
	result := ExplorationStatus{Progress: progress, Drops: make([]Loot, 0)}
	// Each expedition map is a separate room; its authored loot is in space 0.
	if actor.Space != 0 {
		return result, nil
	}
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM exploration_drops d WHERE d.character_id = ? AND `+lootSourceFilter+`
		AND claimed_at IS NULL AND expires_at > UTC_TIMESTAMP(6)
		AND position_x BETWEEN ? AND ? AND position_z BETWEEN ? AND ? ORDER BY id`,
		character.ID, place.room, place.mapKey, minX, maxX, minZ, maxZ)
	if err != nil {
		return ExplorationStatus{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var source string
		var drop Loot
		if err := rows.Scan(&source, &drop.ID, &drop.Position.X, &drop.Position.Z, &drop.Item.Key, &drop.Item.Quantity, &drop.Experience); err != nil {
			return ExplorationStatus{}, err
		}
		if place.permits(source) {
			result.Drops = append(result.Drops, drop)
		}
	}
	return result, rows.Err()
}

func (s *Store) pickUp(ctx context.Context, place lootLocation, account, character, dropID string, actor netcode.ActorState, grid netcode.RecordGrid) (PickupReceipt, error) {
	return withTx(ctx, s, func(tx *sql.Tx) (PickupReceipt, error) {
		profile, err := scanCharacter(tx.QueryRowContext(ctx, `SELECT `+characterColumns+` FROM characters
			WHERE id = ? AND account_id = ? FOR UPDATE`, character, account))
		if err != nil {
			return PickupReceipt{}, err
		}
		progress, err := readProgress(profile)
		if err != nil {
			return PickupReceipt{}, err
		}
		receipt := PickupReceipt{Loot: Loot{ID: dropID}, Progress: progress}
		var claimed, expired bool
		var source string
		err = tx.QueryRowContext(ctx, `SELECT d.room_id, position_x, position_z, item_key, quantity, experience, claimed_at IS NOT NULL,
			expires_at <= UTC_TIMESTAMP(6) FROM exploration_drops d WHERE d.id = ? AND d.character_id = ? AND `+lootSourceFilter+` FOR UPDATE`,
			dropID, character, place.room, place.mapKey).Scan(&source, &receipt.Position.X, &receipt.Position.Z, &receipt.Item.Key,
			&receipt.Item.Quantity, &receipt.Experience, &claimed, &expired)
		if isMissing(err) || (err == nil && !place.permits(source)) {
			return PickupReceipt{}, ErrNotFound
		}
		if err != nil || claimed {
			return receipt, err
		}
		if expired || actor.Health <= 0 || !grid.InView(actor, 0, receipt.Position.X, receipt.Position.Z) || !within(receipt.Position, actor, pickupRange) {
			return PickupReceipt{}, errInteractionOutOfRange
		}
		return settlePickup(ctx, tx, profile, receipt)
	})
}

func settlePickup(ctx context.Context, tx *sql.Tx, character Character, receipt PickupReceipt) (PickupReceipt, error) {
	progress := &receipt.Progress
	total := min(xpLimit, progress.Experience+receipt.Experience)
	progress.Level = min(10_000, progress.Level+int(total/xpPerLevel-progress.Experience/xpPerLevel))
	progress.Experience = total
	var encoded map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &encoded); err != nil {
		return PickupReceipt{}, err
	}
	encoded["level"] = json.RawMessage(fmt.Sprint(progress.Level))
	encoded["experience"] = json.RawMessage(fmt.Sprint(progress.Experience))
	data, err := json.Marshal(encoded)
	if err != nil {
		return PickupReceipt{}, err
	}
	save, err := encodeSave(data)
	if err != nil {
		return PickupReceipt{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE characters SET save_data = ?, save_version = save_version+1 WHERE id = ?`,
		save, character.ID); err != nil {
		return PickupReceipt{}, err
	}
	if err := addItem(ctx, tx, character.ID, receipt.Item); err != nil {
		return PickupReceipt{}, err
	}
	if err := recordAssets(ctx, tx, character.ID, "loot", receipt.ID, 0, receipt.Item); err != nil {
		return PickupReceipt{}, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE exploration_drops SET claimed_at = UTC_TIMESTAMP(6) WHERE id = ?`, receipt.ID)
	return receipt, err
}
