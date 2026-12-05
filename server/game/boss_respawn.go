package game

import (
	"context"
	"log/slog"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) projectBossRespawns(ctx context.Context, local []directory.RoomView,
	applied map[exploration.ReadyBossRespawn]bool, logger *slog.Logger) map[exploration.ReadyBossRespawn]bool {
	var mounts []exploration.BossRespawnMount
	for _, room := range local {
		layout := s.layouts[room.Mode]
		if room.Personal && room.WorldID != "" && layout != nil && len(layout.BossRewards) != 0 {
			mounts = append(mounts, exploration.BossRespawnMount{Room: room.ID, World: room.WorldID, Map: room.Mode})
		}
	}
	ready, err := exploration.ReadyBossRespawns(ctx, s.Store.DB(), mounts)
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("Boss respawn projection delayed", "error", err)
		}
		return applied
	}
	retained := make(map[exploration.ReadyBossRespawn]bool, len(ready))
	for _, boss := range ready {
		if !applied[boss] {
			if _, err := s.SignalRoom(ctx, boss.Room, exploration.BossRespawnSignal, boss.Payload()); err != nil {
				continue
			}
		}
		retained[boss] = true
	}
	return retained
}
