package netcode

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

var errCheckpointBudget = ErrRoomCheckpointBudget

type checkpointFrame struct {
	Actors        []ActorState
	RecordUpserts []RoomRecord          `json:",omitempty"`
	RecordRemoved []checkpointRecordKey `json:",omitempty"`
	RegionChanges []RegionChange        `json:",omitempty"` // First sample seeds both indexes.
}

type checkpointRecordKey struct{ Collection, ID string }

func checkpointContractFingerprint(contracts *wire.StateContracts, signals []string) ([sha256.Size]byte, error) {
	canonical := proto.CloneOf(contracts)
	slices.SortFunc(canonical.Collections, func(a, b *wire.CollectionContract) int {
		return strings.Compare(a.Collection, b.Collection)
	})
	for _, collection := range canonical.Collections {
		slices.Sort(collection.UnreliableFields)
	}
	encoded, err := (proto.MarshalOptions{Deterministic: true}).Marshal(canonical)
	if len(signals) > 0 {
		ordered := slices.Clone(signals)
		slices.Sort(ordered)
		for _, name := range ordered {
			encoded = append(encoded, 0)
			encoded = append(encoded, name...)
		}
	}
	return sha256.Sum256(encoded), err
}

func (h *historyBuffer) captureProjection(snapshot *checkpointSimulation, pending *Frame) error {
	h.mu.RLock()
	defer h.mu.RUnlock()
	tick := snapshot.Tick
	if pending == nil && tick != h.latest || pending != nil && tick != h.latest+1 {
		return ErrRoomRecoveryPending
	}
	first := tick - min(tick, Tick(len(h.frames)-1))
	snapshot.History = make([]checkpointFrame, tick-first+1)
	remaining := MaxRoomCheckpointBytes - sha256.Size - len(snapshot.World)
	var previous []RoomRecord
	for sample := first; sample <= tick; sample++ {
		var actors []ActorState
		var records []RoomRecord
		if pending != nil && sample == tick {
			actors, records = pending.Actors, pending.Records
		} else {
			frame := h.frames[sample%Tick(len(h.frames))]
			actors, records = frame.actors, frame.records
		}
		point := &snapshot.History[sample-first]
		point.Actors = actors
		if !sameRecordSlice(previous, records) {
			var err error
			remaining, err = point.collectRecordChanges(previous, records, remaining)
			if err != nil {
				return err
			}
		}
		previous = records
	}
	if h.regions == nil {
		return nil
	}
	grid := h.regions.grid
	snapshot.Grid = &grid
	// Rewind one copy of the live index. Retain deltas, rather than copying a
	// complete regional view for each sample in the rewind window.
	if h.regions.bytes > int64(remaining) && (pending == nil || first <= h.latest) {
		return errCheckpointBudget
	}
	entries := maps.Clone(h.regions.entries)
	if pending != nil {
		if tick == first {
			for _, change := range pending.RegionChanges {
				key := regionKey(change.Record)
				if change.Remove {
					delete(entries, key)
				} else {
					cell := grid.cell(change.Space, change.X, change.Z)
					entries[key] = regionEntry{cell: cell, record: change.Record, x: change.X, z: change.Z}
				}
			}
		} else {
			snapshot.History[len(snapshot.History)-1].RegionChanges = pending.RegionChanges
			for _, change := range pending.RegionChanges {
				remaining -= change.Record.budgetSize()
				if remaining < 0 {
					return errCheckpointBudget
				}
			}
		}
	}
	for sample := h.latest; sample > first; sample-- {
		before := h.frames[sample%Tick(len(h.frames))].before
		if len(before) == 0 {
			continue
		}
		changes := make([]RegionChange, 0, len(before))
		for key, old := range before {
			var change RegionChange
			if entry, exists := entries[key]; exists {
				change = regionCheckpointValue(entry)
			} else {
				change = RegionChange{Record: RoomRecord{Collection: key.collection, ID: key.id}, Remove: true}
			}
			remaining -= change.Record.budgetSize()
			if remaining < 0 {
				return errCheckpointBudget
			}
			changes = append(changes, change)
			if old.record.ID == "" {
				delete(entries, key)
			} else {
				entries[key] = old
			}
		}
		sortCheckpointChanges(changes)
		snapshot.History[sample-first].RegionChanges = changes
	}
	for _, entry := range entries {
		remaining -= entry.record.budgetSize()
		if remaining < 0 {
			return errCheckpointBudget
		}
	}
	snapshot.History[0].RegionChanges = checkpointRegionSeed(entries)
	return nil
}

func (point *checkpointFrame) collectRecordChanges(previous, current []RoomRecord, remaining int) (int, error) {
	for len(previous) != 0 || len(current) != 0 {
		if len(current) == 0 || len(previous) != 0 && compareRecordKey(previous[0], current[0]) < 0 {
			past := previous[0]
			previous = previous[1:]
			point.RecordRemoved = append(point.RecordRemoved, checkpointRecordKey{past.Collection, past.ID})
			remaining -= past.budgetSize() - len(past.Data)
		} else {
			record := current[0]
			current = current[1:]
			if len(previous) != 0 && compareRecordKey(previous[0], record) == 0 {
				past := previous[0]
				previous = previous[1:]
				if sameCheckpointRecord(past, record) {
					continue
				}
			}
			point.RecordUpserts = append(point.RecordUpserts, record)
			remaining -= record.budgetSize()
		}
		if remaining < 0 {
			return 0, errCheckpointBudget
		}
	}
	return remaining, nil
}

func (point checkpointFrame) applyRecordChanges(previous []RoomRecord) ([]RoomRecord, error) {
	if len(point.RecordUpserts) > MaxRoomRecords || len(point.RecordRemoved) > len(previous) {
		return nil, errors.New("invalid authority checkpoint global record count")
	}
	removed := make(map[checkpointRecordKey]bool, len(point.RecordRemoved))
	for _, key := range point.RecordRemoved {
		if removed[key] {
			return nil, errors.New("duplicate authority checkpoint global removal")
		}
		removed[key] = true
	}
	upserts := make(map[checkpointRecordKey]bool, len(point.RecordUpserts))
	for _, record := range point.RecordUpserts {
		key := checkpointRecordKey{record.Collection, record.ID}
		if removed[key] || upserts[key] {
			return nil, errors.New("duplicate authority checkpoint global record edit")
		}
		upserts[key] = true
	}
	records := make([]RoomRecord, 0, len(previous)+len(point.RecordUpserts))
	for _, record := range previous {
		key := checkpointRecordKey{record.Collection, record.ID}
		if removed[key] {
			delete(removed, key)
		} else if !upserts[key] {
			records = append(records, record)
		}
	}
	if len(removed) != 0 {
		return nil, errors.New("unknown authority checkpoint global removal")
	}
	return append(records, point.RecordUpserts...), nil
}

func sameCheckpointRecord(a, b RoomRecord) bool {
	return a.ID == b.ID && a.Collection == b.Collection && a.Owner == b.Owner && a.Incarnation == b.Incarnation &&
		bytes.Equal(a.Data, b.Data)
}

func regionCheckpointValue(entry regionEntry) RegionChange {
	return RegionChange{Record: entry.record, Space: entry.cell.space, X: entry.x, Z: entry.z}
}

func checkpointRegionSeed(entries map[regionRecordKey]regionEntry) []RegionChange {
	if len(entries) == 0 {
		return nil
	}
	seed := make([]RegionChange, 0, len(entries))
	for _, entry := range entries {
		seed = append(seed, regionCheckpointValue(entry))
	}
	sortCheckpointChanges(seed)
	return seed
}

func sortCheckpointChanges(changes []RegionChange) {
	slices.SortFunc(changes, func(a, b RegionChange) int { return compareRecordKey(a.Record, b.Record) })
}

func (snapshot checkpointSimulation) restore(world ReplayCheckpointWorld, config RoomConfig, grid *RecordGrid,
	fields recordProjectionFields, actorBufferTicks uint32) (_ *historyBuffer, _ Frame, err error) {
	operation := "restore authority checkpoint"
	defer recoverRoomPanic(&err, &operation, snapshot.Tick)
	if snapshot.Tick == 0 || snapshot.Tick >= 1<<52 || len(snapshot.World) == 0 ||
		len(snapshot.History) != int(min(Tick(config.RewindTicks), snapshot.Tick))+1 {
		return nil, Frame{}, errors.New("invalid authority checkpoint simulation window")
	}
	if !sameCheckpointGrid(grid, snapshot.Grid) {
		return nil, Frame{}, errors.New("authority checkpoint regional grid differs from the world")
	}
	if err := world.RestoreReplayState(snapshot.World); err != nil {
		return nil, Frame{}, fmt.Errorf("restore private world: %w", err)
	}
	history, current, err := snapshot.restoreHistory(config, fields)
	if err != nil {
		return nil, Frame{}, err
	}
	if err := history.restoreBufferedActorFrames(snapshot, config, actorBufferTicks); err != nil {
		return nil, Frame{}, err
	}
	worldFrame, err := world.InitialFrame()
	if err != nil {
		return nil, Frame{}, err
	}
	if regional, ok := world.(RegionalWorld); ok {
		restoredGrid := regional.RecordGrid()
		if !sameCheckpointGrid(grid, &restoredGrid) {
			return nil, Frame{}, errors.New("restored world changed its regional grid")
		}
	}
	if worldFrame.RegionGrid != nil {
		return nil, Frame{}, errors.New("the room sets RegionGrid from RegionalWorld.RecordGrid")
	}
	projection, err := normalizeFrame(Frame{Actors: worldFrame.Actors, Records: worldFrame.Records,
		RegionGrid: grid, RegionChanges: worldFrame.RegionChanges}, TickInput{}, config)
	if err != nil || frameDigest(Frame{Actors: projection.Actors}) != frameDigest(Frame{Actors: current.Actors}) ||
		!slices.EqualFunc(projection.Records, current.Records, sameCheckpointRecord) ||
		!slices.EqualFunc(projection.RegionChanges, current.RegionChanges, sameCheckpointPlacement) {
		return nil, Frame{}, errors.New("restored world does not match its authority checkpoint")
	}
	return history, current, nil
}

func (h *historyBuffer) restoreBufferedActorFrames(snapshot checkpointSimulation, config RoomConfig, ticks uint32) error {
	if len(snapshot.BufferedActors) > int(ticks) {
		return errors.New("too many buffered actor frames in checkpoint")
	}
	h.bufferedActors = make([]bufferedActorFrame, ticks)
	first := snapshot.Tick - Tick(len(snapshot.History)-1)
	oldest := first - min(first, Tick(ticks))
	for _, sample := range snapshot.BufferedActors {
		if sample.Tick < oldest || sample.Tick >= first {
			return errors.New("buffered actor frame outside checkpoint history")
		}
		slot := sample.Tick % Tick(ticks)
		if h.bufferedActors[slot].valid {
			return errors.New("duplicate buffered actor frame in checkpoint")
		}
		frame, err := normalizeFrame(Frame{Actors: sample.Actors}, TickInput{Tick: sample.Tick}, config)
		if err != nil {
			return fmt.Errorf("restore buffered actor frame: %w", err)
		}
		h.bufferedActors[slot] = bufferedActorFrame{Tick: sample.Tick, Actors: frame.Actors, valid: true}
	}
	return nil
}

func (snapshot checkpointSimulation) restoreHistory(config RoomConfig, fields recordProjectionFields) (*historyBuffer, Frame, error) {
	first := snapshot.Tick - Tick(len(snapshot.History)-1)
	var history *historyBuffer
	var last Frame
	for index, saved := range snapshot.History {
		tick := first + Tick(index)
		frame := Frame{Actors: saved.Actors, RegionChanges: saved.RegionChanges}
		globalsChanged := len(saved.RecordUpserts)+len(saved.RecordRemoved) != 0
		if globalsChanged {
			var err error
			frame.Records, err = saved.applyRecordChanges(last.Records)
			if err != nil {
				return nil, Frame{}, err
			}
		}
		input := TickInput{Tick: tick}
		var regional *regionIndex
		if history == nil {
			input.Tick = 0 // The oldest sample seeds the entire regional index.
			frame.RegionGrid = snapshot.Grid
			regional = newRegionIndex(snapshot.Grid)
		} else {
			regional = history.regions
		}
		normalized, err := normalizeFrame(frame, input, config)
		if err != nil {
			return nil, Frame{}, err
		}
		if err := fields.markLifetimes(tick, normalized, last.Records, regional); err != nil {
			return nil, Frame{}, err
		}
		if !globalsChanged {
			normalized.Records = last.Records
		}
		if err := regional.validate(normalized); err != nil {
			return nil, Frame{}, err
		}
		if history == nil {
			history = newHistory(config.RewindTicks, normalized)
			history.latest = tick
			slot := tick % Tick(len(history.frames))
			if slot != 0 {
				history.frames[slot], history.frames[0] = history.frames[0], historyFrame{}
			}
		} else {
			normalized.Records = history.append(tick, normalized)
		}
		last = normalized
	}
	last.RegionGrid = snapshot.Grid
	if history.regions != nil {
		last.RegionChanges = checkpointRegionSeed(history.regions.entries)
	}
	return history, last, nil
}

func sameCheckpointGrid(a, b *RecordGrid) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func sameCheckpointPlacement(a, b RegionChange) bool {
	return a.Space == b.Space && a.X == b.X && a.Z == b.Z && a.Remove == b.Remove &&
		sameCheckpointRecord(a.Record, b.Record)
}
