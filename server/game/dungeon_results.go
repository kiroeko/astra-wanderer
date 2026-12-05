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
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

const DungeonClearKind = "dungeon.clear"

type dungeonClear struct {
	Room          string         `json:"room"`
	Epoch         uint64         `json:"epoch"`
	Tick          netcode.Tick   `json:"tick"`
	Mode          string         `json:"mode"`
	At            time.Time      `json:"at"`
	EventClosesAt time.Time      `json:"event_closes_at,omitzero"`
	Reward        *DungeonReward `json:"reward"`
	Recipients    []string       `json:"recipients,omitempty"`
}

func (clear dungeonClear) key() string {
	return fmt.Sprintf("%s/%016x/%d", clear.Room, clear.Epoch, clear.Tick)
}

// DungeonClearCommitter captures eligible seats at the win tick. The host
// accepts the event into its durable outbox before publishing that tick.
func DungeonClearCommitter(submit func(context.Context, outbox.Message) error, mode string,
	rule *DungeonRule) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		index := slices.IndexFunc(batch.Events, func(event netcode.WorldEvent) bool { return event.Kind == combat.DungeonClearedEvent })
		if index < 0 {
			return nil
		}
		recipients, err := dungeonClearRecipients(batch.Events[index], batch.Members)
		if err != nil {
			return err
		}
		clear := dungeonClear{Room: batch.Room, Epoch: batch.Epoch, Tick: batch.Tick, Mode: mode,
			At: batch.OccurredAt, EventClosesAt: rule.Schedule.CloseAt(), Reward: rule.Reward, Recipients: recipients}
		payload, err := json.Marshal(clear)
		if err != nil {
			return err
		}
		return submit(ctx, outbox.Message{Kind: DungeonClearKind, Version: 1, Scope: clear.Room, Key: clear.key(), Payload: payload})
	}
}

func dungeonClearRecipients(event netcode.WorldEvent, members []netcode.RoomMember) ([]string, error) {
	var living []netcode.ActorID
	if err := json.Unmarshal(event.ServerData, &living); err != nil {
		return nil, err
	}
	var recipients []string
	for _, member := range members {
		if slices.Contains(living, member.Actor) &&
			(member.State == netcode.MemberConnected || member.State == netcode.MemberReconnecting) {
			recipients = append(recipients, member.Principal)
		}
	}
	slices.Sort(recipients)
	return slices.Compact(recipients), nil
}

func (clear dungeonClear) valid(message outbox.Message) bool {
	if message.Kind != DungeonClearKind || message.Version != 1 ||
		!keys.Valid(clear.Room, 64) || !keys.Valid(clear.Mode, 64) || clear.Epoch == 0 ||
		clear.Tick == 0 || uint64(clear.Tick) > 4_503_599_627_370_495 || clear.At.IsZero() ||
		message.Scope != clear.Room || message.Key != clear.key() || len(clear.Recipients) > netcode.MaxRoomPlayers ||
		clear.Reward == nil || clear.Reward.validate() != nil {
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
		if err := stageDungeonClear(ctx, tx, clear, digest[:]); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.DungeonCleared, Map: clear.Mode,
			Key: clear.key(), At: clear.At, Characters: clear.Recipients})
	})
	return err
}

func stageDungeonClear(ctx context.Context, tx *sql.Tx, clear dungeonClear, digest []byte) error {
	rule, err := json.Marshal(clear.Reward)
	if err != nil {
		return err
	}
	var inserted string
	err = tx.QueryRowContext(ctx, `INSERT INTO dungeon_completions
		(room_id,room_epoch,mode_key,clear_tick,cleared_at,claim_until,reward_policy,delivery_digest)
		VALUES ($1,$2,$3,$4,$5,$5,$6::jsonb,$7) ON CONFLICT (room_id) DO NOTHING RETURNING room_id`,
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
	if err != nil {
		return err
	}
	if len(clear.Recipients) != 0 {
		if _, err := tx.ExecContext(ctx, `INSERT INTO dungeon_reward_claims (room_id,character_id)
			SELECT $1,c.id FROM characters c JOIN accounts a ON a.id=c.account_id
			WHERE c.id=ANY($2::varchar[]) AND a.deletion_requested_at IS NULL ORDER BY c.id`, clear.Room, clear.Recipients); err != nil {
			return err
		}
	}
	var cutoff *time.Time
	if !clear.EventClosesAt.IsZero() {
		cutoff = &clear.EventClosesAt
	}
	// Set the clock after building the claim roster. Both become visible
	// in the same commit, including after a delayed or recovered delivery.
	_, err = tx.ExecContext(ctx, `UPDATE dungeon_completions SET claim_until=
		GREATEST(cleared_at,LEAST(clock_timestamp()+$2::integer*INTERVAL '1 second',$3::timestamptz)) WHERE room_id=$1`,
		clear.Room, exploration.DungeonRewardSeconds, cutoff)
	return err
}
