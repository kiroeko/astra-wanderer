package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

const GuardDropKind = "exploration.guard-drops"

func (s *Service) PersistGuardDrops(ctx context.Context, m outbox.Message) error {
	return s.PersistGuardDropBatch(ctx, []outbox.Message{m})
}

func (s *Service) PersistGuardDropBatch(ctx context.Context, messages []outbox.Message) error {
	var pending []exploration.PendingDrop
	var defeats []exploration.GuardRewards
	for _, m := range messages {
		if m.Kind != GuardDropKind || m.Version != 1 {
			return fmt.Errorf("unsupported guard-drop kind %q or format %d", m.Kind, m.Version)
		}
		var rewards exploration.GuardRewards
		if err := json.Unmarshal(m.Payload, &rewards); err != nil {
			return err
		}
		if rewards.Room != m.Scope || (len(rewards.Drops) == 0 && len(rewards.Defeats) == 0) || rewards.ExpiresAt.IsZero() ||
			(rewards.WorldID != "" && !keys.Valid(rewards.WorldID, 64)) {
			return errors.New("invalid guard-drop delivery")
		}
		pending = append(pending, pendingGuardDrops(rewards)...)
		if len(rewards.Defeats) != 0 {
			defeats = append(defeats, rewards)
		}
	}
	if err := exploration.StageDrops(ctx, s.Store.DB(), pending); err != nil || len(defeats) == 0 {
		return err
	}
	_, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (struct{}, error) {
		for _, rewards := range defeats {
			if err := s.recordDefeatProgress(ctx, tx, rewards); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, nil
	})
	return err
}

func pendingGuardDrops(rewards exploration.GuardRewards) []exploration.PendingDrop {
	if !rewards.ExpiresAt.After(time.Now()) {
		return nil
	}
	drops := make([]exploration.PendingDrop, 0, len(rewards.Drops))
	for _, d := range rewards.Drops {
		if d.Direct {
			continue
		}
		drops = append(drops, exploration.PendingDrop{Loot: exploration.Loot{ID: d.ID, Position: d.Position, Height: d.Height, Space: d.Space,
			Item:       assets.ItemStack{Key: d.Reward.Item, Quantity: d.Reward.Quantity},
			SourceRoom: rewards.Room, RoomEpoch: rewards.Epoch, DefeatTick: rewards.Tick, GuardActor: d.Guard},
			Room: rewards.Room, Character: d.Character, Map: rewards.MapKey, WorldID: rewards.WorldID, ExpiresAt: rewards.ExpiresAt})
	}
	return drops
}

// GuardDropCommitter binds the exploration rules to the host's durable acceptance function.
func GuardDropCommitter(submit func(context.Context, outbox.Message) error, kind uint32, layout *exploration.Layout) func(context.Context, netcode.RoomEvents) error {
	return guardDropCommitter(submit, kind, layout, "")
}

func guardDropCommitter(submit func(context.Context, outbox.Message) error, kind uint32, layout *exploration.Layout, worldID string) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		rewards, err := layout.ResolveGuardRewards(batch, kind)
		if errors.Is(err, exploration.ErrDropConflict) {
			return postgres.ErrConflict
		}
		if err != nil || len(rewards.Defeats) == 0 {
			return err
		}
		rewards.WorldID = worldID
		payload, err := json.Marshal(rewards)
		if err != nil {
			return err
		}
		key := fmt.Sprintf("%s/%d/%d", batch.Room, batch.Epoch, batch.Tick)
		err = submit(ctx, outbox.Message{Kind: GuardDropKind, Version: 1, Key: key, Scope: batch.Room, Payload: payload})
		if errors.Is(err, outbox.ErrConflict) {
			return postgres.ErrConflict
		}
		return err
	}
}
