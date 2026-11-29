package netcode

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

type budgetSendAttempt struct {
	peer     Connection
	lane     uint8
	delivery Delivery
	data     []byte
}

type budgetTestTransport struct {
	incoming     []TransportEvent
	disconnected []Connection
	attempts     []budgetSendAttempt
	queues       map[Connection][2]LaneQueueStatus
	refuse       func(budgetSendAttempt) bool
}

func (*budgetTestTransport) Pump() error                     { return nil }
func (*budgetTestTransport) Close() error                    { return nil }
func (*budgetTestTransport) ConfigureLanes(Connection) error { return nil }

func (t *budgetTestTransport) Read() (TransportEvent, bool, error) {
	if len(t.incoming) == 0 {
		return TransportEvent{}, false, nil
	}
	event := t.incoming[0]
	t.incoming = t.incoming[1:]
	return event, true, nil
}

func (t *budgetTestTransport) Disconnect(id Connection, _ bool) {
	t.disconnected = append(t.disconnected, id)
}

func (t *budgetTestTransport) Send(id Connection, data []byte, delivery Delivery) (bool, error) {
	return t.SendLane(id, data, delivery, ControlLane)
}

func (t *budgetTestTransport) SendLane(id Connection, data []byte, delivery Delivery, lane uint8) (bool, error) {
	attempt := budgetSendAttempt{id, lane, delivery, bytes.Clone(data)}
	t.attempts = append(t.attempts, attempt)
	return t.refuse == nil || !t.refuse(attempt), nil
}

func (t *budgetTestTransport) LaneStatus(id Connection) ([2]LaneQueueStatus, bool, error) {
	return t.queues[id], true, nil
}

func newBudgetTestServer(t *testing.T, budget SendBudgetConfig) (*Server, *budgetTestTransport) {
	t.Helper()
	transport := &budgetTestTransport{queues: make(map[Connection][2]LaneQueueStatus)}
	config := DefaultServerConfig(func(_ string, ticket []byte) (Admission, error) {
		return Admission{Principal: string(ticket)}, nil
	})
	config.SplitReliableLanes, config.SendBudget = true, budget
	config.JoinTimeout = 50 * time.Millisecond
	s, err := NewServer(transport, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, transport
}

func readyBudgetTestPeer(id Connection) *peer {
	p := newPeer(id, 8)
	p.splitLanes, p.welcomeAcked, p.sentControl = true, true, true
	return p
}

func requireBudgetSends(t *testing.T, transport *budgetTestTransport, wants ...budgetSendAttempt) {
	t.Helper()
	got := transport.attempts
	transport.attempts = nil
	if len(got) != len(wants) {
		t.Fatalf("got %d send attempts, want %d", len(got), len(wants))
	}
	for i, want := range wants {
		actual := got[i]
		if actual.peer != want.peer || actual.lane != want.lane || actual.delivery != want.delivery || !bytes.Equal(actual.data, want.data) {
			t.Fatalf("attempt %d used peer %d lane %d delivery %v and %d bytes, want peer %d lane %d delivery %v and the expected %d bytes",
				i, actual.peer, actual.lane, actual.delivery, len(actual.data), want.peer, want.lane, want.delivery, len(want.data))
		}
	}
}

func TestSendBudgetRefillsPerPeerAndRetainsStateFIFOOnRefusal(t *testing.T) {
	budget := DefaultSendBudgetConfig()
	budget.StateBytesPerSecond = 1024
	s, transport := newBudgetTestServer(t, budget)
	slow, healthy := readyBudgetTestPeer(1), readyBudgetTestPeer(2)
	now := time.Unix(1, 0)
	pages := [4][]byte{}
	for i := range pages {
		pages[i] = bytes.Repeat([]byte{byte(i + 1)}, recordPacketBytes)
	}
	for _, page := range pages[:3] {
		slow.pages <- page
	}
	healthy.pages <- pages[3]
	s.flushAt(slow, now)
	s.flushAt(healthy, now)
	requireBudgetSends(t, transport,
		budgetSendAttempt{slow.id, StateLane, Reliable, pages[0]},
		budgetSendAttempt{slow.id, StateLane, Reliable, pages[1]},
		budgetSendAttempt{healthy.id, StateLane, Reliable, pages[3]},
	)
	if slow.send.state != 0 || healthy.send.state != recordPacketBytes || !bytes.Equal(slow.stagedPage, pages[2]) {
		t.Fatal("state credit or staged head was not isolated to each peer")
	}
	control := []byte("action receipt")
	slow.reliable <- control
	s.flushAt(slow, now.Add(time.Second))
	requireBudgetSends(t, transport, budgetSendAttempt{slow.id, ControlLane, Reliable, control})
	refill := time.Second * recordPacketBytes / time.Duration(budget.StateBytesPerSecond)
	transport.refuse = func(a budgetSendAttempt) bool { return a.lane == StateLane }
	s.flushAt(slow, now.Add(refill))
	requireBudgetSends(t, transport, budgetSendAttempt{slow.id, StateLane, Reliable, pages[2]})
	if !bytes.Equal(slow.stagedPage, pages[2]) || slow.send.state != recordPacketBytes {
		t.Fatal("transport refusal consumed the staged page or its credit")
	}
	transport.refuse = nil
	slow.pages <- pages[3]
	s.flushAt(slow, now.Add(refill))
	requireBudgetSends(t, transport, budgetSendAttempt{slow.id, StateLane, Reliable, pages[2]})
	s.flushAt(slow, now.Add(2*refill))
	requireBudgetSends(t, transport, budgetSendAttempt{slow.id, StateLane, Reliable, pages[3]})
	metrics := s.SendMetrics()
	if slow.stagedPage != nil || metrics.StateBytes != 5*recordPacketBytes || metrics.NativeRefusals != 1 || metrics.StateBudgetWaits == 0 {
		t.Fatalf("unexpected final queue or counters: %+v", metrics)
	}
}

func TestSendBudgetAdmitsLargestRecordDependentEventBatch(t *testing.T) {
	budget := DefaultSendBudgetConfig()
	budget.StateBurstBytes = maxStateMessageCharge
	budget.NativeStatePendingBytes = maxStateMessageCharge
	s, transport := newBudgetTestServer(t, budget)
	p := readyBudgetTestPeer(1)

	revision := ^uint64(0)
	batch := &wire.Events{Epoch: revision, Tick: revision, AfterRecordsTick: &revision}
	for index := range defaultRoomEventsPerTick {
		batch.Items = append(batch.Items, &wire.WorldEvent{
			Kind: ^uint32(0), Source: ^uint32(0), Target: ^uint32(0), Value: -1 << 31,
			Payload: make([]byte, MaxActionPayload), Index: uint32(index),
			PredictionOrigin: &wire.PredictionOrigin{
				ActorId: ^uint32(0), Stream: wire.InputOriginStream_INPUT_ORIGIN_STREAM_ACTION,
				Sequence: revision, Ordinal: ^uint32(0),
			},
		})
	}
	data := packetBytes(&wire.Packet{Body: &wire.Packet_Events{Events: batch}})
	if len(data) <= recordPacketBytes {
		t.Fatalf("fixture does not exceed the record page limit: %d", len(data))
	}
	p.pages <- data
	s.flushAt(p, time.Unix(1, 0))
	if p.stagedPage != nil || s.SendMetrics().StateBytes != uint64(len(data)) {
		t.Fatal("the smallest valid outbound budget blocked a full record-dependent event batch")
	}
	requireBudgetSends(t, transport, budgetSendAttempt{p.id, StateLane, Reliable, data})
}

func TestSendBudgetPreservesNativeControlReserve(t *testing.T) {
	budget := DefaultSendBudgetConfig()
	s, transport := newBudgetTestServer(t, budget)
	p := readyBudgetTestPeer(1)
	now := time.Unix(1, 0)
	page := []byte("reliable state page")
	control := []byte("control message")
	p.pages <- page
	transport.queues[p.id] = [2]LaneQueueStatus{StateLane: {PendingReliable: budget.NativeStatePendingBytes - len(page) + 1}}
	s.flushAt(p, now)
	requireBudgetSends(t, transport)
	now = now.Add(laneSampleInterval)
	transport.queues[p.id] = [2]LaneQueueStatus{ControlLane: {PendingReliable: nativeSendBufferBytes - budget.NativeControlReserveBytes - len(page) + 1}}
	p.reliable <- control
	s.flushAt(p, now)
	requireBudgetSends(t, transport, budgetSendAttempt{p.id, ControlLane, Reliable, control})
	if p.send.state != float64(budget.StateBurstBytes) || !bytes.Equal(p.stagedPage, page) || s.SendMetrics().NativeStateWaits != 2 {
		t.Fatal("native admission should retain the state page and its application credit")
	}
	transport.queues[p.id] = [2]LaneQueueStatus{ControlLane: {PendingReliable: nativeSendBufferBytes - budget.NativeControlReserveBytes - len(page)}}
	s.flushAt(p, now.Add(laneSampleInterval))
	requireBudgetSends(t, transport, budgetSendAttempt{p.id, StateLane, Reliable, page})
}

func TestSendBudgetAdmitsFragmentedSnapshotAsOneUnit(t *testing.T) {
	budget := DefaultSendBudgetConfig()
	s, transport := newBudgetTestServer(t, budget)
	p := readyBudgetTestPeer(1)
	now := time.Unix(1, 0)
	batch := &snapshotBatch{parts: [][]byte{[]byte("first snapshot fragment"), []byte("second snapshot fragment")}}
	total := batch.fragmentBytes()
	p.send.refill(now, budget)
	p.send.realtime = float64(total - 1)
	p.snapshot.Store(batch)
	s.flushAt(p, now)
	requireBudgetSends(t, transport)
	if p.snapshot.Load() != nil || p.send.realtime != float64(total-1) {
		t.Fatal("credit denial must drop the entire snapshot without spending tokens")
	}
	now = now.Add(laneSampleInterval)
	transport.queues[p.id] = [2]LaneQueueStatus{ControlLane: {PendingReliable: nativeSendBufferBytes - budget.NativeControlReserveBytes - total + 1}}
	p.snapshot.Store(batch)
	s.flushAt(p, now)
	requireBudgetSends(t, transport)
	if p.snapshot.Load() != nil {
		t.Fatal("native backpressure must drop the entire snapshot")
	}
	now = now.Add(laneSampleInterval)
	transport.queues[p.id] = [2]LaneQueueStatus{}
	p.snapshot.Store(batch)
	s.flushAt(p, now)
	requireBudgetSends(t, transport,
		budgetSendAttempt{p.id, ControlLane, Unreliable, batch.parts[0]},
		budgetSendAttempt{p.id, ControlLane, Unreliable, batch.parts[1]},
	)
	metrics := s.SendMetrics()
	if metrics.RealtimeBytes != uint64(total) || metrics.RealtimeSkips != 2 {
		t.Fatalf("unexpected realtime counters: %+v", metrics)
	}
}

func TestSplitLanesWelcomeAckReleasesStateAndWrongAckTimesOut(t *testing.T) {
	s, transport := newBudgetTestServer(t, DefaultSendBudgetConfig())
	room, err := s.AddRoom("lobby", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1, 0)
	poll := func(at time.Time) {
		t.Helper()
		if err := s.poll(at); err != nil {
			t.Fatal(err)
		}
	}
	for i, principal := range []string{"ready", "waiting"} {
		id := Connection(i + 1)
		join := &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Version: ProtocolVersion, Room: room.name, Ticket: []byte(principal)}}}
		transport.incoming = append(transport.incoming,
			TransportEvent{Kind: Connected, Connection: id},
			TransportEvent{Kind: Message, Connection: id, Data: packetBytes(join)},
		)
	}
	poll(now)
	advanceTest(t, room, 1)
	ready, waiting := s.peers[1], s.peers[2]
	page := []byte("queued reliable state page")
	ready.pages <- page
	waiting.pages <- page
	ack := func(p *peer, epoch, tick uint64, unreliable bool) {
		message := &wire.Packet{Body: &wire.Packet_WelcomeAck{WelcomeAck: &wire.WelcomeAck{Epoch: epoch, BaselineTick: tick}}}
		transport.incoming = append(transport.incoming, TransportEvent{Kind: Message, Connection: p.id, Data: packetBytes(message), Unreliable: unreliable})
	}
	stamp := ready.welcome.Load()
	if stamp == nil {
		t.Fatal("room did not publish an acknowledgement stamp")
	}
	ack(ready, stamp.epoch, stamp.baselineTick, false) // Before Welcome has reached the transport.
	welcomeAt := now.Add(40 * time.Millisecond)
	poll(welcomeAt)
	if ready.welcomeAcked || len(transport.attempts) != 2 {
		t.Fatal("the first flush should send only Welcome to each peer")
	}
	for _, attempt := range transport.attempts {
		var packet wire.Packet
		if err := proto.Unmarshal(attempt.data, &packet); err != nil || !packet.GetWelcome().GetStateLaneRequiresAck() ||
			attempt.lane != ControlLane || attempt.delivery != Reliable {
			t.Fatalf("unexpected Welcome attempt: %v, %v", &packet, err)
		}
	}
	transport.attempts = nil
	ack(ready, stamp.epoch, stamp.baselineTick, true)
	ack(waiting, stamp.epoch, stamp.baselineTick+1, false)
	poll(now.Add(60 * time.Millisecond))
	requireBudgetSends(t, transport)
	if ready.welcomeAcked || waiting.welcomeAcked || len(s.peers) != 2 {
		t.Fatal("wrong or unreliable acknowledgement opened a lane, or Welcome failed to refresh the deadline")
	}
	ack(ready, stamp.epoch, stamp.baselineTick, false)
	poll(now.Add(70 * time.Millisecond))
	requireBudgetSends(t, transport, budgetSendAttempt{ready.id, StateLane, Reliable, page})
	poll(welcomeAt.Add(s.config.JoinTimeout))
	metrics := s.SendMetrics()
	if s.peers[ready.id] != ready || s.peers[waiting.id] != nil || !slices.Equal(transport.disconnected, []Connection{waiting.id}) ||
		metrics.WelcomeAcks != 1 || metrics.WelcomeAckTimeouts != 1 {
		t.Fatalf("the invalid bootstrap should close only its own connection: %+v", metrics)
	}
}
