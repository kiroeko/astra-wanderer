// Package settlement coordinates competition results and asset delivery.
package settlement

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/seasons"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
)

const TournamentRewardPrefix = "championship."

var ErrAssetCapacity = errors.New("reward exceeds asset capacity")

type Payout struct {
	Gold int64            `json:"gold"`
	Item assets.ItemStack `json:"item"`
}

func (p Payout) Validate() error {
	if p.Gold < 0 || p.Gold > 1_000_000 || p.Item.Quantity < 0 || p.Item.Quantity > 1_000_000 ||
		p.Item.Quantity == 0 && (p.Item.Key != "" || p.Gold == 0) || p.Item.Quantity > 0 && !keys.Valid(p.Item.Key, 64) {
		return postgres.ErrInvalid
	}
	return nil
}

type Notify func(ctx context.Context, tx *sql.Tx, account, key, kind string, payload any) error

// RoomReward describes a game-defined award. CountWin includes ranking in the
// same transaction, and the configured notifier can publish an inbox receipt.
type RoomReward struct {
	ID               string           `json:"id"`
	Source           string           `json:"source"`
	NotificationKind string           `json:"notification_kind,omitempty"`
	CountWin         bool             `json:"count_win"`
	Room             string           `json:"room"`
	Epoch            uint64           `json:"epoch"`
	Tick             uint64           `json:"tick"`
	Mode             string           `json:"mode"`
	Characters       []string         `json:"characters"`
	Gold             int64            `json:"gold"`
	Item             assets.ItemStack `json:"item"`
	OccurredAt       time.Time        `json:"occurred_at"`
}

func (result RoomReward) Normalize() (RoomReward, error) {
	result.OccurredAt = result.OccurredAt.UTC().Truncate(time.Microsecond)
	result.Characters = slices.Clone(result.Characters)
	slices.Sort(result.Characters)
	// The longest notification key is "reward/" + ID + "/" + a 64-byte character key.
	if !keys.Valid(result.ID, 118) || strings.HasPrefix(result.ID, TournamentRewardPrefix) || !keys.Valid(result.Source, 16) ||
		result.NotificationKind != "" && !keys.Valid(result.NotificationKind, 32) ||
		!keys.Valid(result.Room, 64) || !keys.Valid(result.Mode, 64) || result.Epoch == 0 || result.Tick == 0 || result.OccurredAt.IsZero() ||
		len(result.Characters) == 0 || len(result.Characters) > 64 || (Payout{Gold: result.Gold, Item: result.Item}).Validate() != nil {
		return RoomReward{}, postgres.ErrInvalid
	}
	for i, id := range result.Characters {
		if !keys.Valid(id, 64) || i > 0 && id == result.Characters[i-1] {
			return RoomReward{}, postgres.ErrInvalid
		}
	}
	return result, nil
}

func (result RoomReward) ResultKey() results.RewardResultKey {
	return results.RewardResultKey{ID: result.ID, Room: result.Room, Mode: result.Mode, Epoch: result.Epoch, Tick: result.Tick}
}

func ApplyRoomReward(ctx context.Context, db *sql.DB, currency string, notify Notify, result RoomReward) error {
	result, err := result.Normalize()
	if err != nil {
		return err
	}
	if result.NotificationKind != "" && notify == nil {
		return postgres.ErrInvalid
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(encoded)
	_, err = postgres.InTx(ctx, db, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, results.SettleRewardTx(ctx, tx, result.ResultKey(), digest, func(staged bool) ([]results.RewardRecipient, error) {
			return deliverRoomReward(ctx, tx, currency, notify, result, staged)
		})
	})
	return err
}

func deliverRoomReward(ctx context.Context, tx *sql.Tx, currency string, notify Notify, result RoomReward, staged bool) ([]results.RewardRecipient, error) {
	var targets []tournaments.WinTarget
	var season string
	if result.CountWin {
		// Tournament administration and settlement both lock tournaments ahead of accounts and characters.
		var err error
		targets, err = tournaments.LockWinTargetsTx(ctx, tx, result.Mode, result.OccurredAt)
		if err != nil {
			return nil, err
		}
		season, err = seasons.ActiveID(ctx, tx, result.Mode, result.OccurredAt)
		if err != nil {
			return nil, err
		}
	}
	ids, owners, err := characters.RewardRecipientsTx(ctx, tx, result.Characters)
	if err != nil {
		return nil, err
	}
	if !staged && len(ids) != len(result.Characters) {
		return nil, postgres.ErrNotFound
	}
	writers, err := assets.LockCharactersTx(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	recipients := make([]results.RewardRecipient, 0, len(ids))
	for _, id := range ids {
		if result.CountWin {
			if err := seasons.RecordWinTx(ctx, tx, result.Mode, season, id); err != nil {
				return nil, err
			}
			for _, target := range targets {
				if err := target.RecordWin(ctx, id, result.OccurredAt); err != nil {
					return nil, err
				}
			}
		}
		if err := writers.For(id).CreditReward(ctx, currency, result.Source, result.ID, rewardCredits(currency, result.Gold), result.Item); err != nil {
			return nil, rewardAssetError(err)
		}
		if result.NotificationKind != "" {
			if err := notify(ctx, tx, owners[id], "reward/"+result.ID+"/"+id, result.NotificationKind,
				map[string]any{"character_id": id, "result_id": result.ID, "gold": result.Gold, "item": result.Item}); err != nil {
				return nil, err
			}
		}
		recipients = append(recipients, results.RewardRecipient{Character: id, Gold: result.Gold, Item: result.Item.Key, Quantity: result.Item.Quantity})
	}
	return recipients, nil
}

func rewardCredits(currency string, amount int64) assets.WalletAmounts {
	if amount == 0 {
		return nil
	}
	return assets.WalletAmounts{currency: amount}
}

func rewardAssetError(err error) error {
	if errors.Is(err, assets.ErrBalanceLimit) || errors.Is(err, assets.ErrInventoryLimit) {
		return fmt.Errorf("%w: %w", ErrAssetCapacity, economy.AssetError(err))
	}
	return economy.AssetError(err)
}
