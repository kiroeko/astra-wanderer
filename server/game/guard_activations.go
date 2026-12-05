package game

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func (s *Service) projectGuardActivations(ctx context.Context, rooms []directory.RoomView, projected map[string]map[uint32]bool,
	logger *slog.Logger) map[string]map[uint32]bool {
	retained := make(map[string]map[uint32]bool)
	for _, room := range rooms {
		layout := s.layouts[room.Mode]
		if !room.Personal || room.WorldID == "" || layout == nil || !layout.HasGuardActivations() {
			continue
		}
		sent := projected[room.ID]
		if sent == nil {
			sent = make(map[uint32]bool)
		}
		retained[room.ID] = sent
		pending := 0
		for _, rule := range layout.GuardSpawns {
			if rule.NeedsActivation() {
				pending++
			}
		}
		if len(sent) == pending {
			continue
		}
		activations, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) ([]exploration.GuardCooldown, error) {
			return exploration.LoadGuardActivationsTx(ctx, tx, room.WorldID, layout)
		})
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("Guard activation projection delayed", "room", room.ID, "error", err)
			}
			continue
		}
		for _, gate := range activations {
			if sent[gate.Spawn] {
				continue
			}
			if _, err := s.SignalRoom(ctx, room.ID, exploration.GuardSpawnActivationSignal, gate.EncodeActivation()); err == nil {
				sent[gate.Spawn] = true
			}
		}
	}
	return retained
}
