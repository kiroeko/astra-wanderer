package dungeons

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var ErrRewardPending = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_pending",
	Message: "the dungeon has no committed completion yet"}
var ErrRewardCost = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_cost_missing",
	Message: "the character lacks the required dungeon reward resources"}

var ErrRewardExpired = &httpapi.HTTPError{Status: http.StatusGone, Code: "dungeon_reward_expired",
	Message: "the time to claim this dungeon reward has expired"}

type CompletionView struct {
	ClearedAt  time.Time   `json:"cleared_at"`
	ClaimUntil time.Time   `json:"claim_until"`
	Reward     *RewardView `json:"reward,omitempty"`
}

type RewardView struct {
	Rule    Reward         `json:"rule"`
	Receipt *RewardReceipt `json:"receipt,omitempty"`
}

type RewardReceipt struct {
	ID          string          `json:"id"`
	Grant       Assets          `json:"grant"`
	Cost        *Assets         `json:"cost,omitempty"`
	StaminaCost int64           `json:"stamina_cost,omitempty"`
	ClaimedAt   time.Time       `json:"claimed_at"`
	Delivery    assets.Delivery `json:"delivery"`
}

func dungeonRewardReceipt(room string, epoch uint64, character string, rule Reward, at time.Time) RewardReceipt {
	key := fmt.Sprintf("%s/%016x/%s", room, epoch, character)
	digest := sha256.Sum256([]byte(key))
	return RewardReceipt{ID: hex.EncodeToString(digest[:]), Grant: rule.Grant, Cost: rule.Cost, StaminaCost: rule.StaminaCost, ClaimedAt: at.UTC()}
}

func ReadCompletion(ctx context.Context, db rowReader, room, mode string, epoch uint64,
	character string) (*CompletionView, error) {
	var view CompletionView
	var ruleJSON, deliveryJSON []byte
	var eligible bool
	var claimed sql.NullTime
	err := db.QueryRowContext(ctx, `SELECT c.cleared_at,c.claim_until,c.reward_policy,r.character_id IS NOT NULL,r.claimed_at,r.delivery
		FROM dungeon_completions c LEFT JOIN dungeon_reward_claims r ON r.room_id=c.room_id AND r.character_id=$4
		WHERE c.room_id=$1 AND c.mode_key=$2 AND c.room_epoch=$3`, room, mode, epochKey(epoch), character).
		Scan(&view.ClearedAt, &view.ClaimUntil, &ruleJSON, &eligible, &claimed, &deliveryJSON)
	if postgres.IsMissing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if eligible {
		var rule Reward
		if err := json.Unmarshal(ruleJSON, &rule); err != nil {
			return nil, err
		}
		if err := rule.Validate(); err != nil {
			return nil, err
		}
		view.Reward = &RewardView{Rule: rule}
		if claimed.Valid {
			receipt := dungeonRewardReceipt(room, epoch, character, rule, claimed.Time)
			if err := json.Unmarshal(deliveryJSON, &receipt.Delivery); err != nil {
				return nil, err
			}
			view.Reward.Receipt = &receipt
		}
	}
	return &view, nil
}

var ErrQuota = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_quota", Message: "the dungeon reward quota has been used"}

func (d Rule) ClaimPeriod(at time.Time) string {
	at = at.UTC()
	switch d.Quota.Reset {
	case "daily":
		return "daily:" + at.Format(time.DateOnly)
	case "weekly":
		year, week := at.ISOWeek()
		return fmt.Sprintf("weekly:%04d-%02d", year, week)
	case "event":
		return "event:" + d.Schedule.OpensAt.UTC().Format(time.RFC3339Nano)
	default:
		return "total"
	}
}

func (d Rule) spendClaim(ctx context.Context, tx *sql.Tx, account, mode string, at time.Time) error {
	if d.Quota == nil {
		return nil
	}
	var claims uint32
	err := tx.QueryRowContext(ctx, `INSERT INTO dungeon_reward_usage AS usage(account_id,activity_key,period,claims)
		VALUES ($1,$2,$3,1) ON CONFLICT (account_id,activity_key,period) DO UPDATE SET claims=usage.claims+1
		WHERE usage.claims<$4 RETURNING claims`, account, mode, d.ClaimPeriod(at), d.Quota.Count).Scan(&claims)
	if postgres.IsMissing(err) {
		return ErrQuota
	}
	return err
}

func ClaimTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, ruleConfig Rule, staminaRules stamina.Rules, mode, room string, epoch uint64,
	account, character string, canUsePoint func(*RewardPoint) bool) (RewardReceipt, error) {
	view, err := ReadCompletion(ctx, tx, room, mode, epoch, character)
	if err != nil {
		return RewardReceipt{}, err
	}
	if view == nil {
		return RewardReceipt{}, ErrRewardPending
	}
	if view.Reward == nil {
		return RewardReceipt{}, identity.ErrForbidden
	}
	if view.Reward.Receipt != nil {
		return *view.Reward.Receipt, nil
	}
	var at time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return RewardReceipt{}, err
	}
	if !at.Before(view.ClaimUntil) {
		return RewardReceipt{}, ErrRewardExpired
	}
	rule := view.Reward.Rule
	if !canUsePoint(rule.Point) {
		return RewardReceipt{}, exploration.ErrInteractionOutOfRange
	}
	if err := ruleConfig.spendClaim(ctx, tx, account, mode, at); err != nil {
		return RewardReceipt{}, err
	}
	if err := staminaRules.SpendTx(ctx, tx, account, rule.StaminaCost); err != nil {
		return RewardReceipt{}, err
	}
	receipt := dungeonRewardReceipt(room, epoch, character, rule, time.Time{})
	if price := rule.Cost; price != nil {
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "dungeon-exchange", receipt.ID, price.Currencies, price.Item)
		if err != nil {
			return RewardReceipt{}, err
		}
		if !spent {
			return RewardReceipt{}, ErrRewardCost
		}
	}
	var items []assets.ItemStack
	if rule.Grant.Item.Quantity != 0 {
		items = append(items, rule.Grant.Item)
	}
	receipt.Delivery, err = writer.DeliverReward(ctx, assets.GoldCurrency, "dungeon-reward", receipt.ID, rule.Grant.Currencies, items)
	if err != nil {
		return RewardReceipt{}, err
	}
	delivery, err := json.Marshal(receipt.Delivery)
	if err != nil {
		return RewardReceipt{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE dungeon_reward_claims SET claimed_at=statement_timestamp(),delivery=$3::jsonb
		WHERE room_id=$1 AND character_id=$2 AND claimed_at IS NULL RETURNING claimed_at`, room, character, delivery).Scan(&receipt.ClaimedAt)
	if err == nil {
		receipt.ClaimedAt = receipt.ClaimedAt.UTC()
	}
	return receipt, err
}

func epochKey(epoch uint64) string { return fmt.Sprintf("%016x", epoch) }
