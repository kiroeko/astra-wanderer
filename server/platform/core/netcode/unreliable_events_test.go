package netcode

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func unreliableEventPacket(t *testing.T, p *peer) (*wire.Packet, int) {
	t.Helper()
	slot := p.unreliableEvents.Load()
	if slot == nil {
		t.Fatalf("connection %d has no unreliable event batch", p.id)
	}
	var packet wire.Packet
	if err := proto.Unmarshal(slot.data, &packet); err != nil {
		t.Fatal(err)
	}
	return &packet, len(slot.data)
}

func TestUnreliableEventsShareAudienceAndKeepIndependentLatestBatch(t *testing.T) {
	room, world := newRecordEventRoom(t)
	near, _ := joinTest(t, room, 1, "near", nil)
	neighbor, _ := joinTest(t, room, 2, "neighbor", nil)
	world.positions[3] = 21
	far, _ := joinTest(t, room, 3, "far", nil)
	world.records = []RoomRecord{{Collection: "plots", ID: "progress", Data: []byte("open")}}
	world.events = []WorldEvent{
		{Kind: 1, Unreliable: true, Area: &EventPosition{X: 1}},
		{Kind: 2, AfterRecords: true, Recipients: &EventRecipients{Only: []ActorID{1}}},
		{Kind: 3, Unreliable: true, Source: 1, Recipients: &EventRecipients{Only: []ActorID{1, 3}}},
		{Kind: 4, Unreliable: true, Recipients: &EventRecipients{Only: []ActorID{3}}},
		{Kind: 5},
		{Kind: 6, Unreliable: true, Area: &EventPosition{X: 1}, Recipients: &EventRecipients{Except: []ActorID{2}}},
	}
	advanceTest(t, room, 1)
	for _, p := range []*peer{near, neighbor, far} {
		checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 4, 0, false, []uint32{5}, []uint32{4})
		if patch := recvTest(t, p).GetRecords(); patch.GetTick() != 4 || len(patch.GetUpserts()) != 1 {
			t.Fatalf("connection %d did not get the reliable patch: %v", p.id, patch)
		}
	}
	checkRecordEventBatch(t, recvTest(t, near).GetEvents(), 4, 4, true, []uint32{2}, []uint32{1})
	for _, p := range []*peer{near, neighbor, far} {
		if p.queuedReliable() != 0 {
			t.Fatalf("connection %d had unexpected reliable events", p.id)
		}
	}
	nearBatch, _ := unreliableEventPacket(t, near)
	neighborBatch, _ := unreliableEventPacket(t, neighbor)
	farBatch, _ := unreliableEventPacket(t, far)
	checkRecordEventBatch(t, nearBatch.GetEvents(), 4, 0, false, []uint32{1, 3, 6}, []uint32{0, 2, 5})
	checkRecordEventBatch(t, neighborBatch.GetEvents(), 4, 0, false, []uint32{1}, []uint32{0})
	checkRecordEventBatch(t, farBatch.GetEvents(), 4, 0, false, []uint32{4}, []uint32{3})

	first := near.unreliableEvents.Load()
	previousFar := far.unreliableEvents.Load()
	world.events = []WorldEvent{{Kind: 7, Unreliable: true, Recipients: &EventRecipients{Only: []ActorID{1}}}}
	advanceTest(t, room, 1)
	latest, _ := unreliableEventPacket(t, near)
	checkRecordEventBatch(t, latest.GetEvents(), 5, 0, false, []uint32{7}, []uint32{0})
	if near.unreliableEvents.Load() == first || far.unreliableEvents.Load() != previousFar {
		t.Fatal("latest-only replacement was not scoped to the eligible seat")
	}
}

func TestUnreliableEventsKeepFramePrefixWithinTransportBudget(t *testing.T) {
	room, world := newRecordEventRoom(t)
	p, _ := joinTest(t, room, 1, "near", nil)
	const maxItems = 64
	payload := bytes.Repeat([]byte{0xab}, MaxActionPayload)
	world.events = make([]WorldEvent, maxItems)
	for i := range maxItems - 2 {
		world.events[i] = WorldEvent{Kind: uint32(i + 1), Unreliable: true, Payload: payload}
	}
	world.events[maxItems-2] = WorldEvent{Kind: maxItems - 1, Unreliable: true}
	world.events[maxItems-1] = WorldEvent{Kind: maxItems}
	advanceTest(t, room, 1)
	checkRecordEventBatch(t, recvTest(t, p).GetEvents(), 2, 0, false, []uint32{maxItems}, []uint32{maxItems - 1})
	packet, encoded := unreliableEventPacket(t, p)
	batch := packet.GetEvents()
	count := len(batch.GetItems())
	if encoded > maxUnreliableEventPacketBytes || count == 0 || count >= maxItems-2 {
		t.Fatalf("unexpected unreliable batch size: %d bytes, %d items", encoded, count)
	}
	for i, item := range batch.Items {
		if item.Index != uint32(i) || item.Kind != uint32(i+1) || !bytes.Equal(item.Payload, payload) {
			t.Fatalf("budget did not preserve prefix at item %d: index %d kind %d", i, item.Index, item.Kind)
		}
	}
	batch.Items = append(batch.Items, &wire.WorldEvent{Kind: uint32(count + 1), Index: uint32(count), Payload: payload})
	if size := proto.Size(packet); size <= maxUnreliableEventPacketBytes {
		t.Fatalf("next eligible event should exceed the packet budget, got %d bytes", size)
	}
}

type eventSendAttempt struct {
	data     string
	delivery Delivery
}

type eventSendTransport struct {
	Transport
	congested string
	attempts  []eventSendAttempt
}

func (t *eventSendTransport) Send(_ Connection, data []byte, delivery Delivery) (bool, error) {
	t.attempts = append(t.attempts, eventSendAttempt{string(data), delivery})
	return t.congested != string(data), nil
}

func TestUnreliableEventFlushDropsWithoutDisplacingOtherTraffic(t *testing.T) {
	transport := &eventSendTransport{congested: "effects"}
	server := &Server{transport: transport}
	p := newPeer(1, 32)
	p.reliable <- []byte("control")
	p.pong.Store(&datagram{data: []byte("pong")})
	p.snapshot.Store(&snapshotBatch{data: []byte("snapshot")})
	p.pages <- []byte("records")
	p.unreliableEvents.Store(&datagram{data: []byte("effects")})
	if !server.flush(p) {
		t.Fatal("dropping transient effects closed the connection")
	}
	want := []eventSendAttempt{{"control", Reliable}, {"pong", Unreliable}, {"snapshot", Unreliable}, {"records", Reliable}, {"effects", Unreliable}}
	if !slices.Equal(transport.attempts, want) {
		t.Fatalf("send order and delivery class: got %v, want %v", transport.attempts, want)
	}
	transport.attempts = nil
	if !server.flush(p) || len(transport.attempts) != 0 {
		t.Fatalf("the congestion drop was retried: %v", transport.attempts)
	}

	transport.congested = "records"
	p.pages <- []byte("records")
	p.unreliableEvents.Store(&datagram{data: []byte("extras")})
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{{"records", Reliable}}) || p.unreliableEvents.Load() != nil {
		t.Fatalf("optional events competed with backpressured records: %v", transport.attempts)
	}
	transport.congested = ""
	transport.attempts = nil
	if !server.flush(p) || !slices.Equal(transport.attempts, []eventSendAttempt{{"records", Reliable}}) || p.stagedPage != nil {
		t.Fatalf("reliable records did not retry after congestion: %v", transport.attempts)
	}
}

func TestUnreliableEventDeliveryIsVerifiedByReplay(t *testing.T) {
	factory := func(unreliable bool) WorldFactory {
		return func([]byte) (World, error) {
			return &recordEventWorld{testWorld: &testWorld{players: make(map[ActorID]ActorState)},
				events: []WorldEvent{{Kind: 1, Unreliable: unreliable}}}, nil
		}
	}
	var journal bytes.Buffer
	room, err := newRoom("replay-effects", RoomOptions{Config: DefaultRoomConfig(), NewWorld: factory(true), Ruleset: "test/v1", Record: &journal})
	if err != nil {
		t.Fatal(err)
	}
	advanceTest(t, room, 1)
	room.finish(nil)
	if tick, err := Replay(bytes.NewReader(journal.Bytes()), factory(true), nil); err != nil || tick != 1 {
		t.Fatalf("replay of unreliable event failed at tick %d: %v", tick, err)
	}
	_, err = Replay(bytes.NewReader(journal.Bytes()), factory(false), nil)
	var divergence *ReplayDivergence
	if !errors.As(err, &divergence) || divergence.Tick != 1 {
		t.Fatalf("replay did not detect changed delivery at tick 1: %v", err)
	}
}

func TestUnreliableEventCannotWaitForRecords(t *testing.T) {
	room, world := newRecordEventRoom(t)
	world.events = []WorldEvent{{Kind: 1, AfterRecords: true, Unreliable: true}}
	if err := room.advance(t.Context()); err == nil || !strings.Contains(err.Error(), "requires reliable delivery") || room.tick != 0 {
		t.Fatalf("incompatible event was accepted at tick %d: %v", room.tick, err)
	}
}
