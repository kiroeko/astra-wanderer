package game

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const DungeonClearKind = "dungeon.clear"

type dungeonClear struct {
	Room       string         `json:"room"`
	Epoch      uint64         `json:"epoch"`
	Tick       netcode.Tick   `json:"tick"`
	Mode       string         `json:"mode"`
	At         time.Time      `json:"at"`
	Reward     *DungeonReward `json:"reward"`
	Recipients []string       `json:"recipients,omitempty"`
}

func (clear dungeonClear) key() string {
	return fmt.Sprintf("%s/%016x/%d", clear.Room, clear.Epoch, clear.Tick)
}

// DungeonClearCommitter captures eligible seats at the win tick. The host
// accepts the event into its durable outbox before publishing that tick.
func DungeonClearCommitter(submit func(context.Context, outbox.Message) error, mode string,
	rule *DungeonReward) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		if !slices.ContainsFunc(batch.Events, func(event netcode.WorldEvent) bool { return event.Kind == combat.DungeonClearedEvent }) {
			return nil
		}
		clear := dungeonClear{Room: batch.Room, Epoch: batch.Epoch, Tick: batch.Tick, Mode: mode,
			At: batch.OccurredAt, Reward: rule}
		if rule != nil {
			for _, member := range batch.Members {
				if member.Actor != 0 && (member.State == netcode.MemberConnected ||
					rule.Delivery == DungeonRewardStation && member.State == netcode.MemberReconnecting) {
					clear.Recipients = append(clear.Recipients, member.Principal)
				}
			}
			slices.Sort(clear.Recipients)
			clear.Recipients = slices.Compact(clear.Recipients)
		}
		payload, err := json.Marshal(clear)
		if err != nil {
			return err
		}
		return submit(ctx, outbox.Message{Kind: DungeonClearKind, Version: 1, Scope: clear.Room, Key: clear.key(), Payload: payload})
	}
}

func (clear dungeonClear) valid(message outbox.Message) bool {
	if message.Kind != DungeonClearKind || message.Version != 1 ||
		!keys.Valid(clear.Room, 64) || !keys.Valid(clear.Mode, 64) || clear.Epoch == 0 ||
		clear.Tick == 0 || uint64(clear.Tick) > 4_503_599_627_370_495 || clear.At.IsZero() ||
		message.Scope != clear.Room || message.Key != clear.key() || len(clear.Recipients) > netcode.MaxRoomPlayers ||
		(clear.Reward == nil && len(clear.Recipients) != 0) ||
		(clear.Reward != nil && clear.Reward.validate() != nil) {
		return false
	}
	var previous string
	for _, character := range clear.Recipients {
		if !keys.Valid(character, 64) || character <= previous {
			return false
		}
		previous = character
	}
	return true
}

func (s *Service) PersistDungeonClear(ctx context.Context, message outbox.Message) error {
	var clear dungeonClear
	if err := json.Unmarshal(message.Payload, &clear); err != nil || !clear.valid(message) {
		return errors.New("invalid dungeon completion delivery")
	}
	digest := sha256.Sum256(message.Payload)
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, stageDungeonClear(ctx, tx, clear, digest[:])
	})
	if err != nil || clear.Reward == nil || clear.Reward.Delivery != DungeonRewardDirect {
		return err
	}

	// The completion and eligibility are already durable. One player's
	// delayed credit must not prevent a teammate from receiving theirs.
	var failures []error
	for _, character := range clear.Recipients {
		if err := s.deliverDungeonReward(ctx, clear, character); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func stageDungeonClear(ctx context.Context, tx *sql.Tx, clear dungeonClear, digest []byte) error {
	rule, err := json.Marshal(clear.Reward)
	if err != nil {
		return err
	}
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO dungeon_completions
		(room_id,room_epoch,mode_key,clear_tick,cleared_at,reward_policy,delivery_digest)
		VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7) ON CONFLICT (room_id) DO NOTHING RETURNING room_id`,
		clear.Room, epochKey(clear.Epoch), clear.Mode, uint64(clear.Tick), clear.At, rule, digest).Scan(&inserted)
	if postgres.IsMissing(err) {
		var existing []byte
		if err := tx.QueryRowContext(ctx, `SELECT delivery_digest FROM dungeon_completions WHERE room_id=$1`, clear.Room).Scan(&existing); err != nil {
			return err
		}
		if !bytes.Equal(existing, digest) {
			return postgres.ErrConflict
		}
		return nil
	}
	if err != nil || len(clear.Recipients) == 0 {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO dungeon_reward_claims (room_id,character_id)
		SELECT $1,c.id FROM characters c JOIN accounts a ON a.id=c.account_id
		WHERE c.id=ANY($2::varchar[]) AND a.deletion_requested_at IS NULL ORDER BY c.id`, clear.Room, clear.Recipients)
	return err
}

func (s *Service) deliverDungeonReward(ctx context.Context, clear dungeonClear, character string) error {
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		var account string
		err := tx.QueryRowContext(ctx, `SELECT c.account_id FROM dungeon_reward_claims r
			JOIN characters c ON c.id=r.character_id WHERE r.room_id=$1 AND r.character_id=$2 AND r.claimed_at IS NULL`,
			clear.Room, character).Scan(&account)
		if postgres.IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, account, character)
		if postgres.IsMissing(err) {
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		_, err = claimDungeonRewardTx(ctx, tx, writer, clear.Room, clear.Mode, clear.Epoch, character, DungeonRewardDirect, nil)
		return struct{}{}, err
	})
	return err
}
