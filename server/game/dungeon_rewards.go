package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

var errDungeonRewardPending = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_pending",
	Message: "the dungeon has no committed completion yet"}
var errDungeonRewardCost = &httpapi.HTTPError{Status: http.StatusConflict, Code: "dungeon_reward_cost_missing",
	Message: "the character lacks the required dungeon reward resources"}

var errDungeonRewardExpired = &httpapi.HTTPError{Status: http.StatusGone, Code: "dungeon_reward_expired",
	Message: "the time to claim this dungeon reward has expired"}

type DungeonCompletionView struct {
	ClearedAt  time.Time          `json:"cleared_at"`
	ClaimUntil time.Time          `json:"claim_until"`
	Reward     *DungeonRewardView `json:"reward,omitempty"`
}

type DungeonRewardView struct {
	Rule    DungeonReward         `json:"rule"`
	Receipt *DungeonRewardReceipt `json:"receipt,omitempty"`
}

type DungeonRewardReceipt struct {
	ID          string          `json:"id"`
	Grant       DungeonAssets   `json:"grant"`
	Cost        *DungeonAssets  `json:"cost,omitempty"`
	StaminaCost int64           `json:"stamina_cost,omitempty"`
	ClaimedAt   time.Time       `json:"claimed_at"`
	Delivery    assets.Delivery `json:"delivery"`
}

func dungeonRewardReceipt(room string, epoch uint64, character string, rule DungeonReward, at time.Time) DungeonRewardReceipt {
	key := fmt.Sprintf("%s/%016x/%s", room, epoch, character)
	digest := sha256.Sum256([]byte(key))
	return DungeonRewardReceipt{ID: hex.EncodeToString(digest[:]), Grant: rule.Grant, Cost: rule.Cost, StaminaCost: rule.StaminaCost, ClaimedAt: at.UTC()}
}

func readDungeonCompletion(ctx context.Context, db worldStateReader, room, mode string, epoch uint64,
	character string) (*DungeonCompletionView, error) {
	var view DungeonCompletionView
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
		var rule DungeonReward
		if err := json.Unmarshal(ruleJSON, &rule); err != nil {
			return nil, err
		}
		if err := rule.validate(); err != nil {
			return nil, err
		}
		view.Reward = &DungeonRewardView{Rule: rule}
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

func (s *Service) registerDungeonRewards(routes RoomRoutes) {
	routes.ProtectRoom("PUT /v1/rooms/{room}/dungeon-reward", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input passagePlayer
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) {
			return postgres.ErrInvalid
		}
		receipt, err := s.claimDungeonReward(r.Context(), r.PathValue("room"), user, input.Character)
		return httpjson.OK(w, receipt, backpack.HTTPError(err))
	})
}

func (s *Service) claimDungeonReward(ctx context.Context, room string, user identity.Identity, character string) (DungeonRewardReceipt, error) {
	if s.Exploration == nil {
		return DungeonRewardReceipt{}, postgres.ErrNotFound
	}
	var receipt DungeonRewardReceipt
	err := s.Exploration.WithMember(room, user, character, func(seat ExplorationSeat) error {
		member := seat.Observation()
		activity, exists := s.activity(member.Mode)
		if !exists || activity.Dungeon == nil || !member.HasActor || member.Personal {
			return postgres.ErrNotFound
		}
		layout := s.layouts[member.Mode]
		reachable, err := s.dungeonPointReach(ctx, layout, member)
		if err != nil {
			return err
		}
		actor := member.Actor
		receipt, err = postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (DungeonRewardReceipt, error) {
			if _, err := seat.LockCharacter(ctx, tx); err != nil {
				return DungeonRewardReceipt{}, err
			}
			writer, err := assets.LockCharacterTx(ctx, tx, character)
			if err != nil {
				return DungeonRewardReceipt{}, err
			}
			return s.claimDungeonRewardTx(ctx, tx, writer, activity, room, seat.AuthorityEpoch(), user.ID, character,
				func(point *DungeonRewardPoint) bool {
					return reachable(actor, point.Position, point.Radius)
				})
		})
		return err
	})
	return receipt, err
}

func (s *Service) claimDungeonRewardTx(ctx context.Context, tx *sql.Tx, writer assets.Writer, activity Activity, room string, epoch uint64,
	account, character string, canUsePoint func(*DungeonRewardPoint) bool) (DungeonRewardReceipt, error) {
	view, err := readDungeonCompletion(ctx, tx, room, activity.Key, epoch, character)
	if err != nil {
		return DungeonRewardReceipt{}, err
	}
	if view == nil {
		return DungeonRewardReceipt{}, errDungeonRewardPending
	}
	if view.Reward == nil {
		return DungeonRewardReceipt{}, identity.ErrForbidden
	}
	if view.Reward.Receipt != nil {
		return *view.Reward.Receipt, nil
	}
	var at time.Time
	if err := tx.QueryRowContext(ctx, `SELECT clock_timestamp()`).Scan(&at); err != nil {
		return DungeonRewardReceipt{}, err
	}
	if !at.Before(view.ClaimUntil) {
		return DungeonRewardReceipt{}, errDungeonRewardExpired
	}
	rule := view.Reward.Rule
	if !canUsePoint(rule.Point) {
		return DungeonRewardReceipt{}, errInteractionOutOfRange
	}
	if err := activity.spendDungeonClaim(ctx, tx, account, at); err != nil {
		return DungeonRewardReceipt{}, err
	}
	if err := s.stamina.SpendTx(ctx, tx, account, rule.StaminaCost); err != nil {
		return DungeonRewardReceipt{}, err
	}
	receipt := dungeonRewardReceipt(room, epoch, character, rule, time.Time{})
	if price := rule.Cost; price != nil {
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "dungeon-exchange", receipt.ID, price.Currencies, price.Item)
		if err != nil {
			return DungeonRewardReceipt{}, err
		}
		if !spent {
			return DungeonRewardReceipt{}, errDungeonRewardCost
		}
	}
	var items []assets.ItemStack
	if rule.Grant.Item.Quantity != 0 {
		items = append(items, rule.Grant.Item)
	}
	receipt.Delivery, err = writer.DeliverReward(ctx, assets.GoldCurrency, "dungeon-reward", receipt.ID, rule.Grant.Currencies, items)
	if err != nil {
		return DungeonRewardReceipt{}, err
	}
	delivery, err := json.Marshal(receipt.Delivery)
	if err != nil {
		return DungeonRewardReceipt{}, err
	}
	err = tx.QueryRowContext(ctx, `UPDATE dungeon_reward_claims SET claimed_at=statement_timestamp(),delivery=$3::jsonb
		WHERE room_id=$1 AND character_id=$2 AND claimed_at IS NULL RETURNING claimed_at`, room, character, delivery).Scan(&receipt.ClaimedAt)
	if err == nil {
		receipt.ClaimedAt = receipt.ClaimedAt.UTC()
	}
	return receipt, err
}
