package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	lootLifetime = 20 * time.Minute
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
	room, character string
	expiresAt       time.Time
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

func (q *RewardQueue) OnGuardDefeat(defeated uint32, drop exploration.Drop) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		var pending []pendingDrop
		for _, event := range batch.Events {
			if event.Kind != defeated || len(event.Payload) == 0 {
				continue
			}
			position, contributors, ok := exploration.DecodeDefeat(event.Payload)
			if !ok {
				return fmt.Errorf("invalid exploration defeat payload")
			}
			for _, member := range batch.Members {
				if !slices.Contains(contributors, member.Actor) {
					continue
				}
				key := fmt.Sprintf("%s/%d/%d/%d/%s", batch.Room, batch.Epoch, batch.Tick, event.Target, member.Principal)
				digest := sha256.Sum256([]byte(key))
				pending = append(pending, pendingDrop{
					Loot: Loot{ID: hex.EncodeToString(digest[:]), Position: position,
						Item: ItemStack{Key: drop.Item, Quantity: drop.Quantity}, Experience: drop.Experience},
					room: batch.Room, character: member.Principal, expiresAt: batch.OccurredAt.Add(lootLifetime),
				})
			}
		}
		if len(pending) == 0 {
			return nil
		}
		return q.commit(ctx, func(ctx context.Context) error { return q.store.stageDrops(ctx, pending) })
	}
}

// Bound each statement's packet size independently of the number of drops per tick.
const dropRowsPerInsert = 128

func dropInsert(drops []pendingDrop) (string, []any) {
	const prefix = `INSERT INTO exploration_drops
		(id, room_id, character_id, position_x, position_z, item_key, quantity, experience, expires_at) VALUES `
	const tuple = "(?,?,?,?,?,?,?,?,?)"
	args := make([]any, 0, 9*len(drops))
	for _, d := range drops {
		args = append(args, d.ID, d.room, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity,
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
				err := tx.QueryRowContext(ctx, `SELECT room_id = ? AND character_id = ? AND position_x = ? AND position_z = ?
					AND item_key = ? AND quantity = ? AND experience = ? AND expires_at = ? FROM exploration_drops WHERE id = ?`,
					d.room, d.character, d.Position.X, d.Position.Z, d.Item.Key, d.Item.Quantity, d.Experience,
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

func (s *Store) nearbyLoot(ctx context.Context, room string, character Character, actor netcode.ActorState, grid netcode.RecordGrid) (ExplorationStatus, error) {
	progress, err := readProgress(character)
	if err != nil {
		return ExplorationStatus{}, err
	}
	const columns = "id, position_x, position_z, item_key, quantity, experience"
	result := ExplorationStatus{Progress: progress, Drops: make([]Loot, 0)}
	// Each expedition map is a separate room; its authored loot is in space 0.
	if actor.Space != 0 {
		return result, nil
	}
	minX, minZ, maxX, maxZ := grid.ViewBounds(actor)
	rows, err := s.db.QueryContext(ctx, `SELECT `+columns+` FROM exploration_drops WHERE room_id = ? AND character_id = ?
		AND claimed_at IS NULL AND expires_at > UTC_TIMESTAMP(6)
		AND position_x BETWEEN ? AND ? AND position_z BETWEEN ? AND ? ORDER BY id`,
		room, character.ID, minX, maxX, minZ, maxZ)
	if err != nil {
		return ExplorationStatus{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var drop Loot
		if err := rows.Scan(&drop.ID, &drop.Position.X, &drop.Position.Z, &drop.Item.Key, &drop.Item.Quantity, &drop.Experience); err != nil {
			return ExplorationStatus{}, err
		}
		result.Drops = append(result.Drops, drop)
	}
	return result, rows.Err()
}

func (s *Store) pickUp(ctx context.Context, room, account, character, dropID string, actor netcode.ActorState, grid netcode.RecordGrid) (PickupReceipt, error) {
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
		err = tx.QueryRowContext(ctx, `SELECT position_x, position_z, item_key, quantity, experience, claimed_at IS NOT NULL,
			expires_at <= UTC_TIMESTAMP(6) FROM exploration_drops WHERE id = ? AND character_id = ? AND room_id = ? FOR UPDATE`,
			dropID, character, room).Scan(&receipt.Position.X, &receipt.Position.Z, &receipt.Item.Key,
			&receipt.Item.Quantity, &receipt.Experience, &claimed, &expired)
		if isMissing(err) {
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
