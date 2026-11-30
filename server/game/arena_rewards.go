package game

import (
	"context"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/application/settlement"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func OnDefeat(submit func(context.Context, settlement.RoomReward, netcode.RoomEvents) error, mode string, eventKind uint32, target netcode.ActorID, gold int64, item assets.ItemStack) func(context.Context, netcode.RoomEvents) error {
	return func(ctx context.Context, batch netcode.RoomEvents) error {
		for _, event := range batch.Events {
			if event.Kind != eventKind || event.Target != target || event.Source == target {
				continue
			}
			// Arena has one victory per room/epoch/tick. Repeated defeat events
			// in the same tick share the result and its full participant set.
			result := settlement.RoomReward{
				ID:     fmt.Sprintf("%s.%016x.%d", batch.Room, batch.Epoch, batch.Tick),
				Source: "battle", NotificationKind: "battle_reward", CountWin: true,
				Room: batch.Room, Epoch: batch.Epoch, Tick: uint64(batch.Tick), Mode: mode, Gold: gold, Item: item,
				OccurredAt: batch.OccurredAt}
			for _, member := range batch.Members {
				if member.Actor != 0 {
					result.Characters = append(result.Characters, member.Principal)
				}
			}
			if len(result.Characters) == 0 {
				return nil
			}
			return submit(ctx, result, batch)
		}
		return nil
	}
}
