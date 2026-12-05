package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type worldStateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Capture immutable terrain and the monotonic door state. A delayed portal
// recheck can reject a path if it missed a later unlock, but cannot open a
// closed door. Range, health and the final actor pose are checked separately.
func interactionReachability(ctx context.Context, db worldStateReader, layout *exploration.Layout,
	member RoomObservation) (func(netcode.ActorState, spatial.Point) bool, error) {
	if layout.Spatial != nil {
		var opened map[string]bool
		if member.Personal && layout.HasSpatialDoors() {
			var err error
			opened, err = exploration.ReadOpenMechanisms(ctx, db, member.WorldID, layout.Key)
			if err != nil {
				return nil, err
			}
		}
		return func(actor netcode.ActorState, target spatial.Point) bool {
			return layout.SpatialInteractionClear(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, target, opened)
		}, nil
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return nil, err
	}
	var opened map[string]bool
	if member.Personal && catalog.HasPuzzleDoors() {
		if opened, err = exploration.ReadOpenMechanisms(ctx, db, member.WorldID, layout.Key); err != nil {
			return nil, err
		}
	}
	return func(actor netcode.ActorState, target spatial.Point) bool {
		return catalog.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z},
			exploration.Point{X: target.X, Z: target.Z}, opened)
	}, nil
}
