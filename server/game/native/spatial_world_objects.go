//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) crossesSpatialDoor(from, to spatial.Point, body spatial.Cylinder, opened map[string]bool) bool {
	if len(w.doorValues) == 0 {
		return false
	}
	w.doorScratch = w.doors.query(body.Bounds(from).Union(body.Bounds(to)), w.doorScratch)
	for _, id := range w.doorScratch {
		object := w.doorValues[id]
		if !opened[object.Key] && w.lib.cylinderCrosses(from, to, body, *object.OpensVolume) {
			return true
		}
	}
	return false
}

func (w *spatialExpedition) publishSpatialMechanisms(input netcode.TickInput, changed map[string]struct{}, frame *netcode.Frame) error {
	if w.worldObjects.active == nil {
		return nil
	}
	grid := w.RecordGrid()
	visible := make(map[netcode.ChunkID]struct{})
	add := func(id netcode.ActorID) {
		if seat := w.state.Seats[id]; seat != nil {
			grid.VisitNeighborhood(grid.ChunkAt(seat.Space, seat.Position.X, seat.Position.Z), func(cell netcode.ChunkID) {
				visible[cell] = struct{}{}
			})
		}
	}
	for _, player := range input.Players {
		if player.Observing {
			add(player.Actor)
		}
	}
	for _, change := range input.Seats {
		if change.Join {
			add(change.Actor)
		}
	}
	records, err := w.worldObjects.publish(w.layout, nil, grid, visible, changed)
	if err != nil {
		return err
	}
	frame.RegionChanges = append(frame.RegionChanges, records...)
	return nil
}

func (w *spatialExpedition) restoreSpatialMechanisms(state spatialState) (expeditionWorldObjects, error) {
	var objects expeditionWorldObjects
	if state.Mechanisms == nil {
		if len(state.MechanismCells) != 0 {
			return objects, errors.New("spatial checkpoint has mechanism cells without mechanism state")
		}
		return objects, nil
	}
	radius := 2*int(w.RecordGrid().Radius) + 1
	if len(w.layout.WorldObjects) == 0 || len(state.MechanismCells) > len(state.Seats)*radius*radius {
		return objects, errors.New("invalid spatial mechanism projection")
	}
	if err := objects.restore(state.Mechanisms, w.layout, nil); err != nil {
		return objects, err
	}
	objects.visible = make(map[netcode.ChunkID]struct{}, len(state.MechanismCells))
	for _, cell := range state.MechanismCells {
		if _, duplicate := objects.visible[cell]; duplicate || cell.Space > uint32(len(w.mapDef.Simulation.Areas)) {
			return objects, errors.New("invalid mechanism cell in spatial checkpoint")
		}
		objects.visible[cell] = struct{}{}
	}
	return objects, nil
}
