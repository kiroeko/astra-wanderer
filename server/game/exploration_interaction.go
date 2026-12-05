package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type worldStateReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func pointReachability(ctx context.Context, db worldStateReader, layout *exploration.Layout, member RoomObservation) (
	func(netcode.ActorState, spatial.Point, int32) bool, error) {
	geometry, err := readPointInteraction(ctx, db, layout, member, false)
	return geometry.reachable, err
}

type pointInteraction struct {
	layout *exploration.Layout
	planar *exploration.CollisionCatalog
	opened map[string]bool
}

// Capture the map and its door state together. A portal can then recheck the
// final source pose in the room loop without doing database I/O on a tick.
func readPointInteraction(ctx context.Context, db worldStateReader, layout *exploration.Layout, member RoomObservation,
	needsMechanismState bool) (pointInteraction, error) {
	if layout == nil {
		return pointInteraction{}, postgres.ErrNotFound
	}
	geometry := pointInteraction{layout: layout}
	var err error
	if layout.Spatial == nil {
		geometry.planar, err = layout.CollisionCatalog()
		if err != nil {
			return pointInteraction{}, err
		}
	}
	if member.Personal && (needsMechanismState || layout.HasSpatialDoors() || geometry.planar != nil && geometry.planar.HasPuzzleDoors()) {
		geometry.opened, err = exploration.ReadOpenMechanisms(ctx, db, member.WorldID, layout.Key)
	}
	return geometry, err
}

func (geometry pointInteraction) reachable(actor netcode.ActorState, point spatial.Point, radius int32) bool {
	return geometry.layout.CanInteractAt(actor, point, radius) && geometry.pathClear(actor, point)
}

func (geometry pointInteraction) pathClear(actor netcode.ActorState, point spatial.Point) bool {
	if geometry.planar == nil {
		return geometry.layout.SpatialInteractionClear(spatial.Point{X: actor.X, Y: actor.Y, Z: actor.Z}, point, geometry.opened)
	}
	return geometry.planar.InteractionSegmentClear(exploration.Point{X: actor.X, Z: actor.Z},
		exploration.Point{X: point.X, Z: point.Z}, geometry.opened)
}
