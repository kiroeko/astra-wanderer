package netcode

import (
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	maxPendingRecordEventBatches = 256
	maxPendingRecordEventBytes   = 1 << 20
	// GameNetworkingSockets promotes messages above 16,500 bytes to reliable.
	maxUnreliableEventPacketBytes = 16 << 10
	// Leave space for a full prediction origin and the protobuf envelope.
	eventEnvelopeBytes     = 40
	eventItemOverheadBytes = 64
	// Keep the same state-lane headroom for high-count, low-payload batches.
	maxRecordEventPacketBytes = eventEnvelopeBytes + 64*(MaxActionPayload+eventItemOverheadBytes)
)

// CheckReliableEventBudget validates a world's estimated worst simultaneous
// event batches using the same accounting as the authoritative tick.
func CheckReliableEventBudget(immediate, immediatePayload, gated, gatedPayload int) error {
	if eventEnvelopeBytes+immediate*eventItemOverheadBytes+immediatePayload > MaxPacketBytes {
		return errors.New("immediate world events exceed packet budget")
	}
	if eventEnvelopeBytes+gated*eventItemOverheadBytes+gatedPayload > maxRecordEventPacketBytes {
		return errors.New("record-dependent world events exceed packet budget")
	}
	return nil
}

type eventAudience struct {
	grid         *RecordGrid
	center       regionCell
	actors       []ActorState
	filterActors bool
}

func (r *Room) eventAudience(actors []ActorState, observer ActorState, filterActors bool) eventAudience {
	a := eventAudience{actors: actors, filterActors: filterActors}
	if idx := r.latest.regions; idx != nil && observer.ID != 0 {
		a.grid = &idx.grid
		a.center = a.grid.cell(observer.Space, observer.X, observer.Z)
	}
	return a
}

func (a eventAudience) allows(area *EventPosition, source, target ActorID) bool {
	if area != nil && (a.grid == nil || !a.grid.contains(a.center, a.grid.cell(area.Space, area.X, area.Z))) {
		return false
	}
	if a.filterActors {
		if _, found := findActor(a.actors, source); source != 0 && !found {
			return false
		}
		if _, found := findActor(a.actors, target); target != 0 && !found {
			return false
		}
	}
	return true
}

type eventProjection struct {
	immediate    []byte
	unreliable   *datagram
	afterRecords recordEventBatch
}

type queuedRecordEvent struct {
	item *wire.WorldEvent
	area *EventPosition
}

// A projected batch may be reused by seats with the same audience. Recipient
// selection is fixed when a batch is queued. Position and actor visibility
// are checked again on each tick until delivery.
type recordEventBatch struct {
	tick   Tick
	items  []queuedRecordEvent
	bytes  int
	scoped bool
}

func (r *Room) projectEvents(events []WorldEvent, audience eventAudience, excluded eventIndexMask) eventProjection {
	var projection eventProjection
	immediate := make([]*wire.WorldEvent, 0, len(events))
	var unreliable *wire.Events
	var unreliableSize int
	unreliableFull := false
	deferred := &projection.afterRecords
	deferred.tick = r.tick
	for index, event := range events {
		if event.Unreliable && unreliableFull || excluded.contains(index) || !audience.allows(event.Area, event.Source, event.Target) {
			continue
		}
		item := &wire.WorldEvent{Kind: event.Kind, Source: uint32(event.Source), Target: uint32(event.Target),
			Value: event.Value, Payload: event.Payload, Index: uint32(index), PredictionOrigin: event.Origin.wire()}
		switch {
		case event.Unreliable:
			if unreliable == nil {
				unreliable = &wire.Events{Epoch: r.epoch, Tick: uint64(r.tick)}
				unreliableSize = proto.Size(unreliable)
			}
			// Count both length-delimited wrappers: Events.items and Packet.events.
			withItem := unreliableSize + protowire.SizeTag(3) + protowire.SizeBytes(proto.Size(item))
			if protowire.SizeTag(10)+protowire.SizeBytes(withItem) > maxUnreliableEventPacketBytes {
				unreliableFull = true
				continue
			}
			unreliable.Items = append(unreliable.Items, item)
			unreliableSize = withItem
		case event.AfterRecords:
			deferred.items = append(deferred.items, queuedRecordEvent{item: item, area: event.Area})
			deferred.bytes += recordEventCharge(item)
			deferred.scoped = deferred.scoped || event.Area != nil || audience.filterActors && (event.Source != 0 || event.Target != 0)
		default:
			immediate = append(immediate, item)
		}
	}
	if len(immediate) != 0 {
		projection.immediate = packetBytes(&wire.Packet{Body: &wire.Packet_Events{Events: &wire.Events{
			Epoch: r.epoch, Tick: uint64(r.tick), Items: immediate,
		}}})
	}
	if unreliable != nil && len(unreliable.Items) != 0 {
		projection.unreliable = &datagram{data: packetBytes(&wire.Packet{Body: &wire.Packet_Events{Events: unreliable}})}
	}
	return projection
}

func recordEventCharge(item *wire.WorldEvent) int {
	// Include a conservative allowance for the wire object, its audience, and
	// backlog storage in addition to the mode-defined payload.
	charge := len(item.Payload) + 128
	if item.PredictionOrigin != nil {
		charge += 64 // The queued wire origin is a distinct object.
	}
	return charge
}

type recordEventQueue struct {
	batches []recordEventBatch
	bytes   int
}

func (q *recordEventQueue) push(batch recordEventBatch) bool {
	if len(q.batches) >= maxPendingRecordEventBatches || q.bytes+batch.bytes > maxPendingRecordEventBytes {
		return false
	}
	q.batches = append(q.batches, batch)
	q.bytes += batch.bytes
	return true
}

func (q *recordEventQueue) ready(recordsThrough Tick) bool {
	return len(q.batches) != 0 && q.batches[0].tick <= recordsThrough
}

func (q *recordEventQueue) headSent() {
	q.bytes -= q.batches[0].bytes
	q.batches[0] = recordEventBatch{}
	q.batches = q.batches[1:]
	if len(q.batches) == 0 {
		q.batches = nil
	}
}

func (q *recordEventQueue) retain(audience eventAudience) {
	if len(q.batches) == 0 {
		return
	}
	kept := q.batches[:0]
	for _, batch := range q.batches {
		if batch.scoped {
			oldBytes := batch.bytes
			batch.retain(audience)
			q.bytes -= oldBytes - batch.bytes
		}
		if len(batch.items) != 0 {
			kept = append(kept, batch)
		}
	}
	clear(q.batches[len(kept):])
	q.batches = kept
	if len(kept) == 0 {
		q.batches = nil
	}
}

func (batch *recordEventBatch) retain(audience eventAudience) {
	var retained []queuedRecordEvent
	changed := false
	for i, event := range batch.items {
		if !audience.allows(event.area, ActorID(event.item.Source), ActorID(event.item.Target)) {
			if !changed {
				retained = slices.Clone(batch.items[:i])
				changed = true
			}
			batch.bytes -= recordEventCharge(event.item)
			continue
		}
		if changed {
			retained = append(retained, event)
		}
	}
	if changed {
		batch.items = retained
	}
}

// Publish ready batches in the same ordered mailbox as the view they depend
// on. A later eviction patch cannot pass a batch that precedes it.
func (r *Room) publishRecordEvents(s *seat, budget int) int {
	for budget > 0 && s.recordEvents.ready(s.recordsThrough) && r.recordMailboxAvailable(s) {
		batch := s.recordEvents.batches[0]
		items := make([]*wire.WorldEvent, 0, len(batch.items))
		for _, event := range batch.items {
			items = append(items, event.item)
		}
		revision := uint64(s.recordRevision)
		s.peer.pages <- packetBytes(&wire.Packet{Body: &wire.Packet_Events{Events: &wire.Events{
			Epoch: r.epoch, Tick: uint64(batch.tick), Items: items, AfterRecordsTick: &revision,
		}}})
		s.recordEvents.headSent()
		budget--
	}
	return budget
}
