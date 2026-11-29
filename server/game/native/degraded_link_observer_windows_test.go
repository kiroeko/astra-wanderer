//go:build windows && amd64

package native

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type degradedSendCounts struct {
	accepted, refused, failed int
	bytes                     int
}

func (s *degradedSendCounts) observe(size int, accepted bool, err error) {
	switch {
	case err != nil:
		s.failed++
	case accepted:
		s.accepted++
		s.bytes += size
	default:
		s.refused++
	}
}

type degradedEventKey struct {
	actor, kind uint32
	phase       int32
}

type degradedObservedSnapshot struct {
	tick        uint64
	total, sent uint32
	next        uint32
}

type degradedObservedSeat struct {
	id                         netcode.Connection
	actor                      uint32
	epoch, welcomeTick         uint64
	resumeToken                []byte
	baselineComplete           bool
	baselineRecords            int
	recordTick, latestRecord   uint64
	nextRecordPart             uint32
	recordParts, recordPatches int
	snapshot                   degradedObservedSnapshot
	snapshotParts, snapshots   int
	reliable, unreliable       degradedSendCounts
}

// Send is owned by the netcode network loop. Verify is called after that loop
// returns. The counters stop at the GNS Send boundary.
type degradedLinkObserver struct {
	*gns.Endpoint
	byConnection map[netcode.Connection]*degradedObservedSeat
	byActor      [3][]*degradedObservedSeat
	events       map[degradedEventKey]degradedSendCounts
	err          error
}

func newDegradedLinkObserver(endpoint *gns.Endpoint) *degradedLinkObserver {
	return &degradedLinkObserver{
		Endpoint: endpoint, byConnection: make(map[netcode.Connection]*degradedObservedSeat),
		events: make(map[degradedEventKey]degradedSendCounts),
	}
}

func (o *degradedLinkObserver) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	accepted, err := o.Endpoint.Send(id, data, delivery)
	o.recordSend(id, data, delivery, accepted, err)
	return accepted, err
}

func (o *degradedLinkObserver) SendLane(id netcode.Connection, data []byte, delivery netcode.Delivery, lane uint8) (bool, error) {
	accepted, err := o.Endpoint.SendLane(id, data, delivery, lane)
	o.recordSend(id, data, delivery, accepted, err)
	return accepted, err
}

func (o *degradedLinkObserver) recordSend(id netcode.Connection, data []byte, delivery netcode.Delivery, accepted bool, err error) {
	if observeErr := o.observe(id, data, delivery, accepted, err); observeErr != nil && o.err == nil {
		o.err = observeErr
	}
}

func (o *degradedLinkObserver) observe(id netcode.Connection, data []byte, delivery netcode.Delivery, accepted bool, err error) error {
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return fmt.Errorf("decode outbound application message: %w", err)
	}
	admitted := accepted && err == nil
	if welcome := packet.GetWelcome(); welcome != nil && admitted {
		actor, baseline := welcome.GetActorId(), welcome.GetBaseline()
		if delivery != netcode.Reliable || actor < 1 || actor > 2 || baseline == nil ||
			baseline.Epoch == 0 || len(welcome.ResumeToken) == 0 || o.byConnection[id] != nil {
			return fmt.Errorf("invalid accepted welcome on connection %d for actor %d", id, actor)
		}
		seat := &degradedObservedSeat{
			id: id, actor: actor, epoch: baseline.Epoch, welcomeTick: baseline.Tick, resumeToken: welcome.ResumeToken,
			baselineComplete: !welcome.RecordBaselinePending, baselineRecords: len(welcome.Records),
		}
		if seat.baselineComplete {
			seat.latestRecord = baseline.Tick
		}
		o.byActor[actor] = append(o.byActor[actor], seat)
		o.byConnection[id] = seat
	}
	seat := o.byConnection[id]
	if seat == nil {
		if admitted && (packet.GetEvents() != nil || packet.GetRecords() != nil || packet.GetSnapshotPart() != nil) {
			return fmt.Errorf("application data preceded an accepted welcome on connection %d", id)
		}
		return nil
	}
	if delivery == netcode.Reliable {
		seat.reliable.observe(len(data), accepted, err)
	} else {
		seat.unreliable.observe(len(data), accepted, err)
	}
	if events := packet.GetEvents(); events != nil {
		return o.observeEvents(seat, events, len(data), delivery, accepted, err)
	}
	if !admitted {
		return nil
	}
	if records := packet.GetRecords(); records != nil {
		return seat.acceptRecords(records, delivery)
	}
	if part := packet.GetSnapshotPart(); part != nil {
		return seat.acceptSnapshotPart(part, len(data), delivery)
	}
	return nil
}

func (o *degradedLinkObserver) observeEvents(seat *degradedObservedSeat, events *wire.Events, size int,
	delivery netcode.Delivery, accepted bool, sendErr error) error {
	if delivery != netcode.Reliable || events.Epoch != seat.epoch || events.Tick <= seat.welcomeTick || len(events.Items) != 1 {
		return fmt.Errorf("invalid event envelope for actor %d at tick %d", seat.actor, events.Tick)
	}
	event := events.Items[0]
	gated := event.Kind == degradedLinkAfterRecords
	if !gated && event.Kind != degradedLinkImmediate || (events.AfterRecordsTick != nil) != gated ||
		event.Value != 2 && event.Value != 4 || !bytes.Equal(event.Payload, []byte{byte(event.Value)}) {
		return fmt.Errorf("invalid event phase or lane for actor %d: %+v", seat.actor, event)
	}
	if accepted && sendErr == nil && (o.byActor[seat.actor][0] != seat ||
		gated && (!seat.baselineComplete || events.GetAfterRecordsTick() != seat.latestRecord)) {
		return fmt.Errorf("event %d phase %d used a resumed link or passed its record revision for actor %d",
			event.Kind, event.Value, seat.actor)
	}
	key := degradedEventKey{actor: seat.actor, kind: event.Kind, phase: event.Value}
	count := o.events[key]
	count.observe(size, accepted, sendErr)
	o.events[key] = count
	return nil
}

func (s *degradedObservedSeat) acceptRecords(patch *wire.RecordPatch, delivery netcode.Delivery) error {
	if delivery != netcode.Reliable || patch.Epoch != s.epoch || patch.Tick < s.welcomeTick ||
		patch.PartIndex != s.nextRecordPart || patch.PartIndex != 0 && patch.Tick != s.recordTick {
		return fmt.Errorf("invalid reliable record part %d at tick %d for actor %d", patch.PartIndex, patch.Tick, s.actor)
	}
	s.recordTick = patch.Tick
	s.recordParts++
	if !s.baselineComplete {
		s.baselineRecords += len(patch.Upserts)
	}
	if patch.MoreParts {
		s.nextRecordPart++
	} else {
		s.nextRecordPart = 0
		s.latestRecord = patch.Tick
		s.recordPatches++
		s.baselineComplete = true
	}
	return nil
}

func (s *degradedObservedSeat) acceptSnapshotPart(part *wire.SnapshotPart, size int, delivery netcode.Delivery) error {
	const maxDatagramBytes = 16 << 10
	current := &s.snapshot
	if delivery != netcode.Unreliable || size > maxDatagramBytes || part.Epoch != s.epoch || part.Tick <= s.welcomeTick ||
		part.TotalBytes <= maxDatagramBytes || part.TotalBytes > netcode.MaxPacketBytes || len(part.Data) == 0 {
		return fmt.Errorf("invalid unreliable snapshot envelope at tick %d for actor %d", part.Tick, s.actor)
	}
	if part.Index == 0 && part.Tick > current.tick {
		*current = degradedObservedSnapshot{tick: part.Tick, total: part.TotalBytes}
	}
	if part.Index != current.next || part.Tick != current.tick || part.TotalBytes != current.total ||
		uint32(len(part.Data)) > current.total-current.sent {
		return fmt.Errorf("unexpected snapshot part %d at tick %d for actor %d", part.Index, part.Tick, s.actor)
	}
	current.sent += uint32(len(part.Data))
	current.next++
	s.snapshotParts++
	if current.sent == current.total {
		s.snapshots++
	}
	return nil
}

func (o *degradedLinkObserver) Verify(t *testing.T) {
	t.Helper()
	if o.err != nil {
		t.Error(o.err)
	}
	for actor, count := range [3]int{0, 1, 2} {
		if len(o.byActor[actor]) != count {
			t.Errorf("actor %d accepted %d welcomes, want %d", actor, len(o.byActor[actor]), count)
		}
		for generation, seat := range o.byActor[actor] {
			t.Logf("GNS application traffic actor=%d generation=%d connection=%d baseline=%t records=%d record_parts=%d record_patches=%d snapshot_parts=%d fragmented_snapshots=%d reliable=%+v unreliable=%+v",
				actor, generation+1, seat.id, seat.baselineComplete, seat.baselineRecords, seat.recordParts,
				seat.recordPatches, seat.snapshotParts, seat.snapshots, seat.reliable, seat.unreliable)
			if !seat.baselineComplete || seat.baselineRecords == 0 || seat.snapshots == 0 ||
				seat.reliable.bytes == 0 || seat.unreliable.bytes == 0 {
				t.Errorf("actor %d generation %d requires a complete record baseline and at least one fragmented snapshot", actor, generation+1)
			}
			initial := o.byActor[actor][0]
			if generation > 0 && (seat.epoch != initial.epoch || seat.welcomeTick <= initial.welcomeTick ||
				!bytes.Equal(seat.resumeToken, initial.resumeToken)) {
				t.Errorf("actor %d generation %d did not resume the original seat", actor, generation+1)
			}
		}
	}
	for _, phase := range []int32{2, 4} {
		for actor := uint32(1); actor <= 2; actor++ {
			for _, kind := range []uint32{degradedLinkImmediate, degradedLinkAfterRecords} {
				count := o.events[degradedEventKey{actor: actor, kind: kind, phase: phase}]
				t.Logf("GNS application event actor=%d phase=%d kind=%d %+v", actor, phase, kind, count)
				if count.accepted != 1 {
					t.Errorf("actor %d phase %d event %d accepted %d application enqueues, want one",
						actor, phase, kind, count.accepted)
				}
			}
		}
	}
}
