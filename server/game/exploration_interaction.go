package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type worldStateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func readOpenMechanisms(ctx context.Context, db worldStateReader, world, mapKey string) (map[string]bool, error) {
	var state []byte
	if err := db.QueryRowContext(ctx, `SELECT state_data FROM world_states WHERE id=$1 AND personal`, world).Scan(&state); err != nil {
		if backend.IsMissing(err) {
			return nil, backend.ErrNotFound
		}
		return nil, err
	}
	return exploration.OpenMechanisms(state, mapKey)
}

// Capture immutable terrain and the monotonic door state. A delayed portal
// recheck can reject a path if it missed a later unlock, but cannot open a
// closed door. Range, health and the final actor pose are checked separately.
func (s *Service) interactionReachability(ctx context.Context, layout *exploration.Layout,
	member backend.MemberRoom) (func(netcode.ActorState, exploration.Point) bool, error) {
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return nil, err
	}
	var opened map[string]bool
	if member.Room.Personal && catalog.HasPuzzleDoors() {
		if opened, err = readOpenMechanisms(ctx, s.Store.DB(), member.Room.WorldID, layout.Key); err != nil {
			return nil, err
		}
	}
	return func(actor netcode.ActorState, target exploration.Point) bool {
		return catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z}, target, opened)
	}, nil
}
