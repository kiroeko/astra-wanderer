package netcode

import (
	"bytes"
	"errors"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/wire"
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
	view, previous, current []RoomRecord
	next                    RoomRecord
	remove, hasNext         bool
	tick, input             uint64
	part                    uint32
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
				if bytes.Equal(old.Data, t.next.Data) {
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
		if !t.advance() {
			break
		}
	}
	patch.MoreParts = t.hasNext
	t.part++
	return patch
}

func inlineRecordBaseline(view []RoomRecord) (records []*wire.StateRecord, fits bool) {
	if len(view) > recordPacketEntries {
		return nil, false
	}
	size := recordEnvelopeBytes
	for _, record := range view {
		size += record.budgetSize()
		if size > recordPacketBytes {
			return nil, false
		}
	}
	for _, record := range view {
		records = append(records, wireRecord(record))
	}
	return records, true
}

func (r *Room) recordView(receiver ActorID, frame Frame) (view []RoomRecord, fits bool) {
	var index *regionIndex
	if r.latest != nil {
		index = r.latest.regions
	}
	if len(frame.Records) == 0 && index == nil {
		return nil, true
	}
	actor, found := findActor(frame.Actors, receiver)
	if !found {
		return nil, true
	}
	var center regionCell
	var cache *regionViewCache
	if index != nil {
		center = index.grid.cell(actor.Space, actor.X, actor.Z)
		// An arbitrary visibility callback can depend on any authority input.
		// Cache only the built-in spatial and owner policy.
		if s := r.seats[receiver]; s != nil && r.visibleRecord == nil {
			cache = &s.regionView
			if cache.matches(index, center, frame.Records) {
				return cache.view, true
			}
			clear(cache.buckets)
			cache.buckets, cache.globals, cache.view, cache.valid = cache.buckets[:0], nil, nil, false
		}
	}
	var size, runs int
	collect := func(records []RoomRecord) bool {
		start := len(view)
		for _, record := range records {
			if record.Owner != 0 && record.Owner != receiver || r.visibleRecord != nil && !r.visibleRecord(actor, record) {
				continue
			}
			size += record.budgetSize()
			if len(view) == MaxVisibleRecords || size > MaxVisibleRecordBytes {
				return false
			}
			view = append(view, record)
		}
		if len(view) != start {
			runs++
		}
		return true
	}
	if !collect(frame.Records) || !index.visit(center, func(bucket *regionBucket) bool {
		if cache != nil {
			cache.buckets = append(cache.buckets, bucket)
		}
		return collect(bucket.records)
	}) {
		return nil, false
	}
	if runs > 1 {
		slices.SortFunc(view, compareRecordKey)
	}
	if cache != nil {
		cache.center, cache.globals, cache.view, cache.valid = center, frame.Records, view, true
	}
	return view, true
}

func (r *Room) publishRecords(s *seat, view []RoomRecord) {
	if s.recordTransfer == nil {
		if sameRecordSlice(s.records, view) {
			return
		}
		transfer := recordTransfer{previous: s.records, current: view, view: view, tick: uint64(r.tick), input: s.stepInputs.consumed}
		if !transfer.advance() {
			s.records = view
			return
		}
		s.recordTransfer = &transfer
	}
	// The room is the sole gameplay writer for this joined peer. Keep room
	// for action receipts and events, even when the transport stops draining.
	limit := min(recordBurst, cap(s.peer.reliable)-r.config.PeerInboxSize-1)
	for range recordBurst {
		if len(s.peer.reliable) >= limit {
			return
		}
		t := s.recordTransfer
		patch := t.nextPart(r.epoch)
		s.peer.sendReliable(packetBytes(&wire.Packet{Body: &wire.Packet_Records{Records: patch}}))
		if !patch.MoreParts {
			s.records = t.view
			s.recordTransfer = nil
			return
		}
	}
}
