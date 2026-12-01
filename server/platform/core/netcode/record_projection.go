package netcode

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	// GNS promotes unreliable packets above 16,500 bytes to reliable.
	maxRecordProjectionBytes = 16 << 10
	maxRecordProjectionItems = 128
	maxProjectionScan        = 256
)

type recordProjectionFields map[string]map[string]string

func projectionFields(contracts *wire.StateContracts) recordProjectionFields {
	var fields recordProjectionFields
	for _, collection := range contracts.Collections {
		if len(collection.UnreliableFields) == 0 {
			continue
		}
		if fields == nil {
			fields = make(recordProjectionFields)
		}
		names := make(map[string]string, len(collection.UnreliableFields))
		for _, name := range collection.UnreliableFields {
			names[name] = collection.Fields[name]
		}
		fields[collection.Collection] = names
	}
	return fields
}

func (fields recordProjectionFields) scalarType(record RoomRecord) string {
	names := fields[record.Collection]
	if len(names) == 0 {
		return ""
	}
	index := strings.LastIndexByte(record.ID, '.')
	if index < 1 {
		return ""
	}
	return names[record.ID[index+1:]]
}

// Only live records carry private generations. Global and regional lifetimes
// are checked separately, so moving a key between them starts a new lifetime.
func (fields recordProjectionFields) markLifetimes(tick Tick, frame Frame, globals []RoomRecord, regions *regionIndex) error {
	if len(fields) == 0 {
		return nil
	}
	for i := range frame.Records {
		record := &frame.Records[i]
		scalar := fields.scalarType(*record)
		if scalar == "" {
			continue
		}
		var prior RoomRecord
		if index, ok := slices.BinarySearchFunc(globals, *record, compareRecordKey); ok {
			prior = globals[index]
		}
		if err := record.markProjectionGeneration(tick, prior, scalar); err != nil {
			return err
		}
	}
	for i := range frame.RegionChanges {
		change := &frame.RegionChanges[i]
		scalar := fields.scalarType(change.Record)
		if change.Remove || scalar == "" {
			continue
		}
		var prior RoomRecord
		if regions != nil {
			prior = regions.entries[regionKey(change.Record)].record
		}
		if err := change.Record.markProjectionGeneration(tick, prior, scalar); err != nil {
			return err
		}
	}
	return nil
}

func (record *RoomRecord) markProjectionGeneration(tick Tick, prior RoomRecord, scalar string) error {
	if (prior.projectionGeneration == 0 || !bytes.Equal(prior.Data, record.Data)) && !validProjectionScalar(record.Data, scalar) {
		return fmt.Errorf("projected record %s/%s requires a valid %s scalar", record.Collection, record.ID, scalar)
	}
	if prior.projectionGeneration != 0 && prior.Owner == record.Owner && prior.Incarnation == record.Incarnation {
		record.projectionGeneration = prior.projectionGeneration
	} else {
		record.projectionGeneration = tick + 1
	}
	return nil
}

func validProjectionScalar(data []byte, scalar string) bool {
	if !json.Valid(data) {
		return false
	}
	value := bytes.TrimSpace(data)
	switch scalar {
	case "bool":
		return bytes.Equal(value, []byte("true")) || bytes.Equal(value, []byte("false"))
	case "int64":
		_, err := strconv.ParseInt(string(value), 10, 64)
		return err == nil
	case "float64":
		n, err := strconv.ParseFloat(string(value), 64)
		return err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
	case "string":
		return value[0] == '"' && validProjectionText(value)
	default:
		return false
	}
}

// The JSON syntax check allows unpaired surrogate escapes. The SDK needs
// Unicode scalar text, so enforce pairing while leaving other escapes intact.
func validProjectionText(value []byte) bool {
	if !utf8.Valid(value) {
		return false
	}
	for index := 1; index < len(value)-1; index++ {
		if value[index] != '\\' {
			continue
		}
		index++
		if value[index] != 'u' {
			continue
		}
		code, _ := strconv.ParseUint(string(value[index+1:index+5]), 16, 16) // JSON syntax was checked.
		index += 4
		if code >= 0xdc00 && code <= 0xdfff {
			return false
		}
		if code < 0xd800 || code > 0xdbff {
			continue
		}
		if index+6 >= len(value)-1 || value[index+1] != '\\' || value[index+2] != 'u' {
			return false
		}
		low, _ := strconv.ParseUint(string(value[index+3:index+7]), 16, 16)
		if low < 0xdc00 || low > 0xdfff {
			return false
		}
		index += 6
	}
	return true
}

// A seat's anchor identifies the reliable revision at which this generation
// became available. Generation zero is reserved for edits that remove a key.
type recordProjectionAnchor struct {
	key        regionRecordKey
	generation Tick
	anchorTick uint64
}

func compareRegionRecordKey(a, b regionRecordKey) int {
	if c := cmp.Compare(a.collection, b.collection); c != 0 {
		return c
	}
	return cmp.Compare(a.id, b.id)
}

func compareProjectionAnchor(a recordProjectionAnchor, key regionRecordKey) int {
	return compareRegionRecordKey(a.key, key)
}

func (s *seat) anchorInlineRecords(view *recordSelection, tick Tick) {
	for _, record := range view.ordered() {
		if record.projectionGeneration != 0 {
			s.projectionAnchors = append(s.projectionAnchors, recordProjectionAnchor{
				key: regionKey(record), generation: record.projectionGeneration, anchorTick: uint64(tick),
			})
		}
	}
}

func (s *seat) commitProjectionEdits(edits []recordProjectionAnchor) {
	if len(edits) == 0 {
		return
	}
	previous := s.projectionAnchors
	next := make([]recordProjectionAnchor, 0, len(previous)+len(edits))
	for _, edit := range edits {
		for len(previous) != 0 && compareProjectionAnchor(previous[0], edit.key) < 0 {
			next, previous = append(next, previous[0]), previous[1:]
		}
		if len(previous) != 0 && previous[0].key == edit.key {
			previous = previous[1:]
		}
		if edit.generation != 0 {
			next = append(next, edit)
		}
	}
	s.projectionAnchors = append(next, previous...)
}

func (r *Room) projectedRecord(anchor recordProjectionAnchor, observer ActorState, globals []RoomRecord) (RoomRecord, bool) {
	var current RoomRecord
	if regions := r.latest.regions; regions != nil {
		if entry, present := regions.entries[anchor.key]; present {
			if !regions.grid.contains(regions.grid.cell(observer.Space, observer.X, observer.Z), entry.cell) {
				return RoomRecord{}, false
			}
			current = entry.record
		}
	}
	if current.ID == "" {
		key := RoomRecord{Collection: anchor.key.collection, ID: anchor.key.id}
		if index, found := slices.BinarySearchFunc(globals, key, compareRecordKey); found {
			current = globals[index]
		}
	}
	return current, current.projectionGeneration == anchor.generation && r.recordVisible(observer, current)
}

func (r *Room) recordProjectionDue() bool {
	if r.projectionRequested == r.tick {
		return true
	}
	if interval := Tick(r.config.RecordProjectionIntervalTicks); interval != 0 {
		return r.tick%interval == 0
	}
	return r.recordPublishThrough == r.tick
}

func (r *Room) publishRecordProjection(s *seat, frame Frame) {
	previous := s.peer.recordProjection.Load()
	start, rankStart := s.projectionCursor, s.projectionRank.cursor
	if previous != nil {
		// Refresh this window rather than replacing it with a different set of
		// keys. Slow polling must still allow every visible field a turn.
		start, rankStart = s.projectionStart, s.projectionRank.start
	}
	var next *datagram
	var cursor, rankCursor regionRecordKey
	if r.projectionPriority == nil {
		next, cursor = r.buildRecordProjection(s, frame, start)
	} else {
		next, cursor, rankCursor = r.buildPrioritizedRecordProjection(s, frame, start, rankStart)
	}
	if !s.peer.recordProjection.CompareAndSwap(previous, next) {
		return // The transport consumed the previous window while we built it.
	}
	s.projectionStart, s.projectionCursor = start, cursor
	s.projectionRank = projectionWindow{start: rankStart, cursor: rankCursor}
}

func (r *Room) buildRecordProjection(s *seat, frame Frame, start regionRecordKey) (*datagram, regionRecordKey) {
	anchors := s.projectionAnchors
	if len(anchors) == 0 {
		return nil, regionRecordKey{}
	}
	observer, found := findControlledActor(frame.Actors, s.id)
	if !found {
		return nil, start
	}
	index, _ := slices.BinarySearchFunc(anchors, start, compareProjectionAnchor)
	index %= len(anchors)
	projection := newRecordProjectionPacket(r.epoch, r.tick)
	for range min(len(anchors), maxProjectionScan) {
		anchor := anchors[index]
		if record, visible := r.projectedRecord(anchor, observer, frame.Records); visible &&
			!projection.add(record, anchor.anchorTick, maxRecordProjectionBytes) {
			break // Start the next datagram with this visible key.
		}
		index = (index + 1) % len(anchors)
		if len(projection.message.Items) == maxRecordProjectionItems {
			break
		}
	}
	return projection.datagram(), anchors[index].key
}

type recordProjectionPacket struct {
	message   *wire.RecordProjection
	bodyBytes int
}

func newRecordProjectionPacket(epoch uint64, tick Tick) recordProjectionPacket {
	message := &wire.RecordProjection{Epoch: epoch, Tick: uint64(tick)}
	return recordProjectionPacket{message, proto.Size(message)}
}

func (p *recordProjectionPacket) add(record RoomRecord, anchorTick uint64, limit int) bool {
	item := &wire.ProjectedRecord{Key: wireRecordKey(record), AnchorTick: anchorTick, Data: record.Data}
	withItem := p.bodyBytes + protowire.SizeTag(3) + protowire.SizeBytes(proto.Size(item))
	if protowire.SizeTag(13)+protowire.SizeBytes(withItem) > limit {
		return false
	}
	p.message.Items = append(p.message.Items, item)
	p.bodyBytes = withItem
	return true
}

func (p *recordProjectionPacket) datagram() *datagram {
	if len(p.message.Items) == 0 {
		return nil
	}
	return &datagram{data: packetBytes(&wire.Packet{Body: &wire.Packet_RecordProjection{RecordProjection: p.message}})}
}
