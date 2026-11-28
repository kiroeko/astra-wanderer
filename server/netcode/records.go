package netcode

import (
	"bytes"
	"errors"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/wire"
)

const (
	MaxRoomRecords        = 1024
	MaxRoomRecordBytes    = 256 << 10
	MaxVisibleRecords     = 128
	MaxVisibleRecordBytes = 24 << 10
	MaxRecordData         = 1024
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

func recordChanges(previous, current []RoomRecord) (upserts []*wire.StateRecord, removed []*wire.RecordKey) {
	for _, next := range current {
		for len(previous) > 0 && compareRecordKey(previous[0], next) < 0 {
			removed = append(removed, wireRecordKey(previous[0]))
			previous = previous[1:]
		}
		if len(previous) > 0 && compareRecordKey(previous[0], next) == 0 {
			unchanged := bytes.Equal(previous[0].Data, next.Data)
			previous = previous[1:]
			if unchanged {
				continue
			}
		}
		upserts = append(upserts, wireRecord(next))
	}
	for _, old := range previous {
		removed = append(removed, wireRecordKey(old))
	}
	return upserts, removed
}

func (r *Room) recordView(receiver ActorID, frame Frame) (view []RoomRecord, fits bool) {
	if len(frame.Records) == 0 {
		return nil, true
	}
	actor, found := findActor(frame.Actors, receiver)
	if !found {
		return nil, true
	}
	var size int
	for _, record := range frame.Records {
		if record.Owner != 0 && record.Owner != receiver || r.visibleRecord != nil && !r.visibleRecord(actor, record) {
			continue
		}
		size += record.budgetSize()
		if len(view) == MaxVisibleRecords || size > MaxVisibleRecordBytes {
			return nil, false
		}
		view = append(view, record)
	}
	return view, true
}

func (r *Room) publishRecords(s *seat, view []RoomRecord) {
	upserts, removed := recordChanges(s.records, view)
	s.records = view
	if len(upserts)+len(removed) == 0 {
		return
	}
	s.peer.sendReliable(packetBytes(&wire.Packet{Body: &wire.Packet_Records{Records: &wire.RecordPatch{
		Epoch: r.epoch, Tick: uint64(r.tick), Upserts: upserts, Removed: removed, LastInputSequence: s.stepInputs.consumed,
	}}}))
}
