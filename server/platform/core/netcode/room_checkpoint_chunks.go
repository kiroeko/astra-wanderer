package netcode

import (
	"errors"
	"maps"
	"slices"
)

type checkpointChunkCenter struct {
	Actor ActorID
	Cell  ChunkID
}

type checkpointChunkCell struct {
	Cell       ChunkID
	Observers  int
	GraceUntil Tick `json:",omitempty"`
}

type checkpointChunks struct {
	Centers []checkpointChunkCenter `json:",omitempty"`
	Cells   []checkpointChunkCell   `json:",omitempty"`
	Next    []ChunkChange           `json:",omitempty"`
}

func (r *Room) captureCheckpointChunks(tick Tick, pending *Frame) (*checkpointChunks, error) {
	catalog, usesChunks := r.world.(ChunkWorld)
	if !usesChunks {
		return nil, nil
	}
	if len(r.chunkActivity.resident)+len(r.nextChunks) > MaxRoomCheckpointBytes/30 {
		return nil, errCheckpointBudget
	}
	activity, next := r.chunkActivity, r.nextChunks
	if pending != nil {
		// The result is committed before network publication. Plan the next
		// chunk input with the logical links completing this tick; the new
		// host will reconcile live observations after their new baselines.
		activity = activity.fork()
		ids := slices.Sorted(maps.Keys(r.seats))
		next = activity.updateAt(catalog, r.latest.regions.grid, tick, ids, pending.Actors, func(id ActorID) bool {
			s := r.seats[id]
			return s != nil && s.peer != nil && !s.peer.gone.Load() && !s.peer.stop.Load()
		})
	}
	if len(activity.resident)+len(next) > MaxRoomCheckpointBytes/30 {
		return nil, errCheckpointBudget
	}
	chunks := &checkpointChunks{Next: next, Cells: make([]checkpointChunkCell, 0, len(activity.resident))}
	for _, actor := range slices.Sorted(maps.Keys(activity.centers)) {
		chunks.Centers = append(chunks.Centers, checkpointChunkCenter{Actor: actor, Cell: checkpointChunkID(activity.centers[actor])})
	}
	for cell, count := range activity.resident {
		chunks.Cells = append(chunks.Cells, checkpointChunkCell{Cell: checkpointChunkID(cell), Observers: count, GraceUntil: activity.deadline[cell]})
	}
	slices.SortFunc(chunks.Cells, func(a, b checkpointChunkCell) int { return compareChunkID(a.Cell, b.Cell) })
	return chunks, nil
}

func (a chunkActivity) fork() chunkActivity {
	a.centers, a.resident, a.deadline = maps.Clone(a.centers), maps.Clone(a.resident), maps.Clone(a.deadline)
	a.expiring = maps.Clone(a.expiring)
	for tick, cells := range a.expiring {
		a.expiring[tick] = maps.Clone(cells)
	}
	return a
}

func checkpointChunkID(cell regionCell) ChunkID { return ChunkID{cell.space, cell.x, cell.z} }

func checkpointRegionCell(cell ChunkID) regionCell { return regionCell{cell.Space, cell.X, cell.Z} }

func (r *Room) restoreCheckpointChunks(saved *checkpointChunks, actors []ActorState) error {
	catalog, usesChunks := r.world.(ChunkWorld)
	if (saved != nil) != usesChunks {
		return errors.New("authority checkpoint chunk capability differs from the world")
	}
	if saved == nil {
		return nil
	}
	grid := r.latest.regions.grid
	activity := chunkActivity{centers: make(map[ActorID]regionCell, len(saved.Centers)),
		resident: make(map[regionCell]int, len(saved.Cells)), deadline: make(map[regionCell]Tick),
		expiring: make(map[Tick]map[regionCell]struct{})}
	expected := make(map[regionCell]int)
	for _, center := range saved.Centers {
		actor, present := findControlledActor(actors, center.Actor)
		cell := checkpointRegionCell(center.Cell)
		if _, duplicate := activity.centers[center.Actor]; duplicate || !present ||
			r.seats[center.Actor] == nil || grid.cell(actor.Space, actor.X, actor.Z) != cell {
			return errors.New("invalid authority checkpoint chunk observer")
		}
		activity.centers[center.Actor] = cell
		grid.visitCells(cell, func(cell regionCell) {
			if catalog.ChunkExists(checkpointChunkID(cell)) {
				expected[cell]++
			}
		})
	}
	for _, entry := range saved.Cells {
		cell := checkpointRegionCell(entry.Cell)
		if _, duplicate := activity.resident[cell]; duplicate || !catalog.ChunkExists(entry.Cell) ||
			entry.Observers != expected[cell] {
			return errors.New("invalid authority checkpoint resident chunk")
		}
		delete(expected, cell)
		activity.resident[cell] = entry.Observers
		if entry.Observers > 0 {
			if entry.GraceUntil != 0 {
				return errors.New("observed checkpoint chunk has an idle deadline")
			}
			continue
		}
		if entry.GraceUntil <= r.tick || entry.GraceUntil > r.tick+Tick(grid.IdleGraceTicks) {
			return errors.New("invalid authority checkpoint chunk grace")
		}
		activity.deadline[cell] = entry.GraceUntil
		if activity.expiring[entry.GraceUntil] == nil {
			activity.expiring[entry.GraceUntil] = make(map[regionCell]struct{})
		}
		activity.expiring[entry.GraceUntil][cell] = struct{}{}
	}
	if len(expected) != 0 {
		return errors.New("authority checkpoint omitted observed chunks")
	}
	for i, change := range saved.Next {
		_, resident := activity.resident[checkpointRegionCell(change.Cell)]
		if resident != change.Awake || !catalog.ChunkExists(change.Cell) ||
			(i > 0 && compareChunkID(saved.Next[i-1].Cell, change.Cell) >= 0) {
			return errors.New("invalid authority checkpoint chunk transition")
		}
	}
	r.chunkActivity, r.nextChunks = activity, saved.Next
	return nil
}
