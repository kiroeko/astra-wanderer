package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
)

type Payout struct {
	Gold int64     `json:"gold"`
	Item ItemStack `json:"item"`
}

func (p Payout) Validate() error {
	if p.Gold < 0 || p.Gold > 1_000_000 || p.Item.Quantity < 0 || p.Item.Quantity > 1_000_000 ||
		p.Item.Quantity == 0 && (p.Item.Key != "" || p.Gold == 0) || p.Item.Quantity > 0 && !ValidKey(p.Item.Key, 64) {
		return ErrInvalid
	}
	return nil
}

type Inventory = economyapp.Inventory

// RoomReward describes one game-defined payout to its recipients. ID identifies
// the same intent across retries. Source labels the asset ledger; an empty
// NotificationKind suppresses inbox delivery. CountWin includes ranking in
// the same transaction as assets and the result receipt.
type RoomReward struct {
	ID               string    `json:"id"`
	Source           string    `json:"source"`
	NotificationKind string    `json:"notification_kind,omitempty"`
	CountWin         bool      `json:"count_win"`
	Room             string    `json:"room"`
	Epoch            uint64    `json:"epoch"`
	Tick             uint64    `json:"tick"`
	Mode             string    `json:"mode"`
	Characters       []string  `json:"characters"`
	Gold             int64     `json:"gold"`
	Item             ItemStack `json:"item"`
	OccurredAt       time.Time `json:"occurred_at"`
}

type RewardReceipt = economyapp.RewardReceipt

func (result RoomReward) normalized() (RoomReward, error) {
	result.OccurredAt = result.OccurredAt.UTC().Truncate(time.Microsecond)
	result.Characters = slices.Clone(result.Characters)
	slices.Sort(result.Characters)
	// The longest notification key is "reward/" + ID + "/" + a 64-byte character key.
	if !ValidKey(result.ID, 118) || strings.HasPrefix(result.ID, tournamentRewardPrefix) || !ValidKey(result.Source, 16) ||
		result.NotificationKind != "" && !ValidKey(result.NotificationKind, 32) ||
		!ValidKey(result.Room, 64) || !ValidKey(result.Mode, 64) || result.Epoch == 0 || result.Tick == 0 || result.OccurredAt.IsZero() ||
		len(result.Characters) == 0 || len(result.Characters) > 64 || (Payout{Gold: result.Gold, Item: result.Item}).Validate() != nil {
		return RoomReward{}, ErrInvalid
	}
	for index, id := range result.Characters {
		if !ValidKey(id, 64) || index > 0 && id == result.Characters[index-1] {
			return RoomReward{}, ErrInvalid
		}
	}
	return result, nil
}

func (s *Store) ApplyRoomReward(ctx context.Context, result RoomReward) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	key := result.ID
	_, err = InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		committed, err := lockRoomRewardResult(ctx, tx, result, digest)
		if err != nil || committed {
			return struct{}{}, err
		}
		var targets []tournaments.WinTarget
		var seasonKey string
		if result.CountWin {
			// Tournament locks precede account and character locks in both result
			// settlement and tournament administration.
			targets, err = tournaments.LockWinTargetsTx(ctx, tx, result.Mode, result.OccurredAt)
			if err != nil {
				return struct{}{}, err
			}
			seasonKey, err = seasons.ActiveID(ctx, tx, result.Mode, result.OccurredAt)
			if err != nil {
				return struct{}{}, err
			}
		}
		recipients, owners, err := lockRoomRewardRecipients(ctx, tx, result.Characters)
		if err != nil {
			return struct{}{}, err
		}
		for _, id := range recipients {
			if result.CountWin {
				if err := addRankedWin(ctx, tx, result.Mode, seasonKey, id); err != nil {
					return struct{}{}, err
				}
				for _, target := range targets {
					if err := target.ApplyWinTx(ctx, tx, id, result.OccurredAt); err != nil {
						return struct{}{}, err
					}
				}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO room_reward_receipts (result_id, character_id, gold, item_key, quantity)
				VALUES ($1, $2, $3, $4, $5)`, key, id, result.Gold, result.Item.Key, result.Item.Quantity); err != nil {
				return struct{}{}, err
			}
			if err := creditReward(ctx, tx, id, result.Source, key, goldWalletDelta(result.Gold), result.Item); err != nil {
				return struct{}{}, rewardAssetError(err)
			}
			if result.NotificationKind == "" {
				continue
			}
			if err := inbox.NotifyTx(ctx, tx, owners[id], "reward/"+key+"/"+id, result.NotificationKind,
				map[string]any{"character_id": id, "result_id": key, "gold": result.Gold, "item": result.Item}); err != nil {
				return struct{}{}, err
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE room_reward_results SET committed_at = statement_timestamp() WHERE id = $1`, key)
		return struct{}{}, err
	})
	return err
}

func rewardAssetError(err error) error {
	if errors.Is(err, ErrConflict) || errors.Is(err, assets.ErrInventoryLimit) {
		return fmt.Errorf("%w: %w", errRewardAssetCapacity, err)
	}
	return err
}

func lockRoomRewardResult(ctx context.Context, tx *sql.Tx, result RoomReward, digest [32]byte) (committed bool, err error) {
	if err := registerRoomRewardResult(ctx, tx, result, digest); err != nil {
		return false, err
	}
	var previous []byte
	err = tx.QueryRowContext(ctx, `SELECT digest, committed_at IS NOT NULL
		FROM room_reward_results WHERE id = $1 FOR UPDATE`, result.ID).Scan(&previous, &committed)
	if err == nil && !bytes.Equal(previous, digest[:]) {
		err = ErrConflict
	}
	return committed, err
}

func registerRoomRewardResult(ctx context.Context, tx *sql.Tx, result RoomReward, digest [32]byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO room_reward_results (id, room_id, room_epoch, tick, mode_key, digest)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (id) DO NOTHING`,
		result.ID, result.Room, result.Epoch, result.Tick, result.Mode, digest[:])
	return err
}

func lockRoomRewardRecipients(ctx context.Context, tx *sql.Tx, characters []string) ([]string, map[string]string, error) {
	recipients, owners, err := roomRewardRecipients(ctx, tx, characters)
	if err != nil {
		return nil, nil, err
	}
	if err := economyapp.LockAccounts(ctx, tx, owners, nil, nil); err != nil {
		return nil, nil, err
	}
	return recipients, owners, economyapp.LockCharacters(ctx, tx, recipients)
}

// A durable result keeps its original digest even if an account was removed
// before delivery. Unknown character IDs still fail the whole transaction.
func roomRewardRecipients(ctx context.Context, tx *sql.Tx, ids []string) ([]string, map[string]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT recipient.id, c.account_id, d.id IS NOT NULL
		FROM unnest($1::varchar[]) WITH ORDINALITY AS recipient(id, ord)
		LEFT JOIN characters c ON c.id = recipient.id
		LEFT JOIN deleted_characters d ON d.id = recipient.id ORDER BY recipient.ord`, ids)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	recipients := make([]string, 0, len(ids))
	owners := make(map[string]string, len(ids))
	for rows.Next() {
		var id string
		var owner sql.NullString
		var deleted bool
		if err := rows.Scan(&id, &owner, &deleted); err != nil {
			return nil, nil, err
		}
		if deleted {
			continue
		}
		if !owner.Valid {
			return nil, nil, ErrNotFound
		}
		recipients = append(recipients, id)
		owners[id] = owner.String
	}
	return recipients, owners, rows.Err()
}

func (s *Store) ownsCharacter(ctx context.Context, account, character string) error {
	return economyapp.RequireCharacterOwner(ctx, s.db, account, character)
}

// LockCharacterAssets serializes a game payout with other asset changes.
// Call it before writing a balance or its ledger in the same transaction.
func LockCharacterAssets(ctx context.Context, tx *sql.Tx, character string) error {
	return economyapp.LockCharacters(ctx, tx, []string{character})
}
