package netcode

import (
	"bytes"
	"errors"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

const (
	MaxRoomRecords        = 65_536
	MaxRoomRecordBytes    = 32 << 20
	MaxVisibleRecords     = 65_536
	MaxVisibleRecordBytes = 32 << 20
	MaxRecordData         = 1024

	// Limit application messages independently of the committed view size.
	recordPacketEntries = 128
	recordPacketBytes   = 24 << 10
	recordEnvelopeBytes = 48 // maximum Packet/RecordPatch header, including part index
	recordBurst         = 4  // parts per seat per tick, and maximum bulk backlog
)

// RoomRecord is a named, atomic gameplay value. Owner restricts delivery to a
// single actor when nonzero. Its data format belongs to the mode.
type RoomRecord struct {
	Collection string
	ID         string
	Owner      ActorID
	Data       []byte
	// Incarnation is a gameplay-defined lifetime token. Change it when a
	// projected record is replaced in-place under the same key.
	Incarnation          uint64 `json:",omitempty"`
	projectionGeneration Tick
}

// budgetSize includes both keys and a conservative allowance for protobuf framing.
func (r RoomRecord) budgetSize() int {
	return len(r.Collection) + len(r.ID) + len(r.Data) + 16
}

func normalizeRecords(input []RoomRecord) ([]RoomRecord, error) {
	if len(input) > MaxRoomRecords {
		return nil, errors.New("too many records")
	}
	if len(input) == 0 {
		return nil, nil
	}
	records := slices.Clone(input)
	slices.SortFunc(records, compareRecordKey)
	var size int
	for i, record := range records {
		if len(record.Data) > MaxRecordData || !validRecordName(record.Collection, 32) || !validRecordName(record.ID, 48) {
			return nil, errors.New("invalid record key or payload")
		}
		if i > 0 && compareRecordKey(records[i-1], record) == 0 {
			return nil, errors.New("duplicate record key")
		}
		size += record.budgetSize()
		if size > MaxRoomRecordBytes {
			return nil, errors.New("record payloads exceed the room budget")
		}
		records[i].Data = slices.Clone(record.Data)
		records[i].projectionGeneration = 0
	}
	return records, nil
}

func validRecordName(value string, limit int) bool {
	if len(value) == 0 || len(value) > limit {
		return false
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_' || c == '.') {
			return false
		}
	}
	return true
}

func compareRecordKey(a, b RoomRecord) int {
	if cmp := strings.Compare(a.Collection, b.Collection); cmp != 0 {
		return cmp
	}
	return strings.Compare(a.ID, b.ID)
}

func wireRecordKey(record RoomRecord) *wire.RecordKey {
	return &wire.RecordKey{Collection: record.Collection, Id: record.ID}
}

func wireRecord(record RoomRecord) *wire.StateRecord {
	return &wire.StateRecord{Key: wireRecordKey(record), Data: record.Data}
}

// Published record slices are immutable and may be shared across ticks.
func sameRecordSlice(a, b []RoomRecord) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// The two slices belong to immutable published views. Walk them once and
// materialize wire objects only for the part currently entering the mailbox.
type recordTransfer struct {
	view              *recordSelection
	previous, current []RoomRecord
	next              RoomRecord
	remove, hasNext   bool
	tick, input       uint64
	part              uint32
	projectionEdits   []recordProjectionAnchor
}

func (t *recordTransfer) advance() bool {
	for len(t.previous) > 0 || len(t.current) > 0 {
		t.remove = len(t.current) == 0 || len(t.previous) > 0 && compareRecordKey(t.previous[0], t.current[0]) < 0
		if t.remove {
			t.next, t.previous = t.previous[0], t.previous[1:]
		} else {
			t.next, t.current = t.current[0], t.current[1:]
			if len(t.previous) > 0 && compareRecordKey(t.previous[0], t.next) == 0 {
				old := t.previous[0]
				t.previous = t.previous[1:]
				if old.projectionGeneration == t.next.projectionGeneration &&
					(t.next.projectionGeneration != 0 || bytes.Equal(old.Data, t.next.Data)) {
					continue
				}
			}
		}
		t.hasNext = true
		return true
	}
	t.hasNext = false
	return false
}

func (t *recordTransfer) nextPart(epoch uint64) *wire.RecordPatch {
	patch := &wire.RecordPatch{Epoch: epoch, Tick: t.tick, LastInputSequence: t.input, PartIndex: t.part}
	size := recordEnvelopeBytes
	for range recordPacketEntries {
		charge := t.next.budgetSize()
		if t.remove {
			charge -= len(t.next.Data)
		}
		if size+charge > recordPacketBytes {
			break
		}
		size += charge
		if t.remove {
			patch.Removed = append(patch.Removed, wireRecordKey(t.next))
		} else {
			patch.Upserts = append(patch.Upserts, wireRecord(t.next))
		}
		if t.next.projectionGeneration != 0 {
			edit := recordProjectionAnchor{key: regionKey(t.next)}
			if !t.remove {
				edit.generation, edit.anchorTick = t.next.projectionGeneration, t.tick
			}
			t.projectionEdits = append(t.projectionEdits, edit)
		}
		if !t.advance() {
			break
		}
	}
	patch.MoreParts = t.hasNext
	t.part++
	return patch
}

func inlineRecordBaseline(view *recordSelection) (records []*wire.StateRecord, fits bool) {
	if view.count > recordPacketEntries || view.bytes+recordEnvelopeBytes > recordPacketBytes {
		return nil, false
	}
	for _, record := range view.ordered() {
		records = append(records, wireRecord(record))
	}
	return records, true
}

func (s *seat) resetRecords() {
	s.records = nil
	s.recordTransfer = nil
	s.regionView = regionViewCache{}
	s.recordRevision, s.recordsThrough = 0, 0
	s.recordEvents = recordEventQueue{}
	s.projectionAnchors = nil
	s.projectionStart = regionRecordKey{}
	s.projectionCursor = regionRecordKey{}
	s.projectionRank = projectionWindow{}
}

func (r *Room) publishRecords(s *seat, view *recordSelection) int {
	if len(s.recordEvents.batches) == 0 {
		return r.publishRecordParts(s, view, recordBurst)
	}
	budget := r.publishRecordEvents(s, recordBurst)
	if s.recordEvents.ready(s.recordsThrough) {
		return 0 // Ready effects stay ahead of new record revisions.
	}
	budget = r.publishRecordParts(s, view, budget)
	return r.publishRecordEvents(s, budget)
}

func (r *Room) recordMailboxAvailable(s *seat) bool {
	// Keep capacity for independent controls, including action receipts.
	return len(s.peer.pages) < cap(s.peer.pages) &&
		s.peer.queuedReliable() < cap(s.peer.reliable)-r.config.PeerInboxSize-1
}

func (r *Room) publishRecordParts(s *seat, view *recordSelection, budget int) int {
	if s.recordTransfer == nil {
		if view == nil {
			return budget // No new view is due. Ready events can still drain.
		}
		if s.records == view {
			s.recordsThrough = r.tick
			return budget
		}
		previous := s.records
		if previous == nil {
			previous = emptySelection
		}
		var temporary selectionDelta
		cache := &temporary
		if r.visibleRecord == nil && r.latest != nil && r.latest.regions != nil {
			cache = &s.regionView.delta
			if !previous.private && !view.private {
				cache = &r.publicRegions.delta
			}
		}
		old, next := cache.candidates(previous, view)
		transfer := recordTransfer{previous: old, current: next, view: view, tick: uint64(r.tick), input: s.stepInputs.consumed}
		if !transfer.advance() {
			s.records = view
			s.recordsThrough = r.tick
			return budget
		}
		s.recordTransfer = &transfer
	}
	for budget > 0 {
		if !r.recordMailboxAvailable(s) {
			r.regionTelemetry.backpressured++
			break
		}
		t := s.recordTransfer
		patch := t.nextPart(r.epoch)
		data := packetBytes(&wire.Packet{Body: &wire.Packet_Records{Records: patch}})
		// Only the room writes this queue. Its capacity was checked before
		// consuming the next part, so the send cannot block a simulation step.
		s.peer.pages <- data
		r.regionTelemetry.sent(len(data))
		budget--
		if !patch.MoreParts {
			s.records = t.view
			s.recordRevision, s.recordsThrough = Tick(t.tick), Tick(t.tick)
			s.commitProjectionEdits(t.projectionEdits)
			s.recordTransfer = nil
			break
		}
	}
	return budget
}
