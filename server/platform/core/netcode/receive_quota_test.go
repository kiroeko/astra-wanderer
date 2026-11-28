package netcode

import (
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestReceiveQuotaRefillsAndCountsIndependentLimits(t *testing.T) {
	config := ReceiveQuotaConfig{MessagesPerSecond: 2, BytesPerSecond: 1024, BurstMessages: 2, BurstBytes: maxInboundPacketBytes}
	s := &Server{config: ServerConfig{ReceiveQuota: config}}
	p := newPeer(1, 16)
	now := time.Unix(1, 0)
	move := TransportEvent{Unreliable: true, Data: packetBytes(&wire.Packet{Body: &wire.Packet_Move{
		Move: &wire.Move{Epoch: 1, Sequence: 1, X: 1},
	}})}
	for range 2 {
		if !s.acceptReceive(p, move, now) {
			t.Fatal("valid move within burst was rejected")
		}
	}
	if s.acceptReceive(p, move, now) || p.stop.Load() || !s.acceptReceive(p, move, now.Add(500*time.Millisecond)) {
		t.Fatal("unreliable quota did not discard one move and refill")
	}
	want := ReceiveQuotaMetrics{MessageLimitHits: 1, UnreliableDrops: 1}
	if got := s.ReceiveQuotaMetrics(); got != want {
		t.Fatalf("message quota counters = %+v, want %+v", got, want)
	}

	s.config.ReceiveQuota.BurstMessages = 8
	p = newPeer(2, 16)
	action := TransportEvent{Data: packetBytes(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: 1, Sequence: 1, Kind: 1, IssuedTick: 1, Payload: make([]byte, MaxActionPayload),
	}}})}
	for range config.BurstBytes / len(action.Data) {
		if !s.acceptReceive(p, action, now) {
			t.Fatal("valid action within burst was rejected")
		}
	}
	if s.acceptReceive(p, action, now) || !p.stop.Load() ||
		recvTest(t, p).GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_OVERLOADED {
		t.Fatal("byte quota did not close the reliable stream with OVERLOADED")
	}
	want.ByteLimitHits, want.ReliableCloses = 1, 1
	if got := s.ReceiveQuotaMetrics(); got != want {
		t.Fatalf("byte quota counters = %+v, want %+v", got, want)
	}
}

func TestReceiveQuotaPollPreservesHealthyPeerAndReliableResume(t *testing.T) {
	s, transport := serverForRoomFaults(t)
	s.config.ReceiveQuota = ReceiveQuotaConfig{
		MessagesPerSecond: 2, BytesPerSecond: 1024, BurstMessages: 3, BurstBytes: maxInboundPacketBytes,
	}
	room, err := s.AddRoom("quota", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	now := time.Unix(1, 0)
	poll := func() {
		t.Helper()
		if err := s.poll(now); err != nil {
			t.Fatal(err)
		}
	}
	send := func(id Connection, body *wire.Packet, unreliable bool) {
		t.Helper()
		transport.incoming <- TransportEvent{Kind: Message, Connection: id, Data: packetBytes(body), Unreliable: unreliable}
	}
	reply := func(id Connection) *wire.Packet {
		t.Helper()
		var packet wire.Packet
		select {
		case event := <-transport.outgoing:
			if err := proto.Unmarshal(event.Data, &packet); err != nil || event.Connection != id {
				t.Fatalf("unexpected reliable packet for connection %d: %v (error %v)", event.Connection, &packet, err)
			}
		default:
			t.Fatalf("missing reliable reply for connection %d", id)
		}
		return &packet
	}
	join := func(id Connection, principal string, token []byte) *wire.Welcome {
		t.Helper()
		transport.incoming <- TransportEvent{Kind: Connected, Connection: id}
		send(id, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
			Version: ProtocolVersion, Room: room.name, Ticket: []byte(principal), ResumeToken: token,
		}}}, false)
		poll()
		advanceTest(t, room, 1)
		poll()
		packet := reply(id)
		if packet.GetWelcome() == nil {
			t.Fatalf("missing welcome for connection %d: %v", id, packet)
		}
		return packet.GetWelcome()
	}
	first := join(1, "mover", nil)
	healthy := join(2, "healthy", nil)
	for seq := uint64(1); seq <= 3; seq++ {
		send(1, &wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: room.epoch, Sequence: seq, X: 1}}}, true)
	}
	poll()
	advanceTest(t, room, 1)
	poll()
	if s.peers[1] == nil || room.seats[ActorID(first.ActorId)].moveSequence != 2 ||
		s.ReceiveQuotaMetrics().UnreliableDrops != 1 {
		t.Fatal("the third move should be dropped without closing the peer")
	}

	action := &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
		Epoch: room.epoch, Sequence: 1, Kind: 2, IssuedTick: uint64(room.tick + 1),
	}}}
	send(1, action, false)
	send(2, action, false)
	poll()
	failure := reply(1)
	if failure.GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_OVERLOADED || s.peers[1] != nil {
		t.Fatalf("over-budget reliable action did not close the connection: %v", failure)
	}
	advanceTest(t, room, 1)
	poll()
	result := reply(2)
	if result.GetResult().GetSequence() != 1 || room.seats[ActorID(healthy.ActorId)].actionSeq != 1 {
		t.Fatalf("healthy peer did not receive its action result: %v", result)
	}

	resumed := join(3, "", first.ResumeToken)
	if resumed.ActorId != first.ActorId || resumed.LastActionSequence != 0 {
		t.Fatalf("resume did not restore the original seat and its pending action: %v", resumed)
	}
	send(3, action, false)
	poll()
	advanceTest(t, room, 1)
	poll()
	retried := reply(3)
	if retried.GetResult().GetSequence() != 1 {
		t.Fatalf("resent action got no result after resume: %v", retried)
	}
	if got := s.ReceiveQuotaMetrics(); got != (ReceiveQuotaMetrics{MessageLimitHits: 2, UnreliableDrops: 1, ReliableCloses: 1}) {
		t.Fatalf("unexpected quota counters %+v", got)
	}
}

func TestReceiveQuotaSustainedUnreliableClosesOneConnection(t *testing.T) {
	p := newPeer(1, 1)
	s := &Server{config: ServerConfig{ReceiveQuota: ReceiveQuotaConfig{
		MessagesPerSecond: 1, BytesPerSecond: 1, BurstMessages: 1, BurstBytes: maxInboundPacketBytes,
	}}}
	now := time.Unix(1, 0)
	ping := TransportEvent{Unreliable: true, Data: packetBytes(&wire.Packet{Body: &wire.Packet_Ping{
		Ping: &wire.Ping{Epoch: 1, Nonce: 1},
	}})}
	if !s.acceptReceive(p, ping, now) {
		t.Fatal("first heartbeat was rejected")
	}
	for range maxUnreliableDropsPerSecond {
		if s.acceptReceive(p, ping, now) || p.stop.Load() {
			t.Fatal("excess heartbeat should drop until the cutoff")
		}
	}
	if s.acceptReceive(p, ping, now) || !p.stop.Load() ||
		recvTest(t, p).GetFailure().GetCode() != wire.FailureCode_FAILURE_CODE_OVERLOADED ||
		s.ReceiveQuotaMetrics().SustainedUnreliableCloses != 1 {
		t.Fatal("sustained excess should close the connection with OVERLOADED")
	}
}

func TestReceiveQuotaDefaultAllowsHighTickRates(t *testing.T) {
	s := &Server{config: DefaultServerConfig(nil)}
	p := newPeer(1, 1)
	start := time.Unix(1, 0)
	traffic := []TransportEvent{
		{Unreliable: true, Data: packetBytes(&wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{Epoch: 1, Sequence: 1, X: 1}}})},
		{Data: packetBytes(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: 1, Sequence: 1, Kind: 1, IssuedTick: 1, Payload: make([]byte, MaxActionPayload),
		}}})},
		{Data: packetBytes(&wire.Packet{Body: &wire.Packet_Inputs{Inputs: &wire.InputBatch{
			Epoch: 1, FirstSequence: 1,
			Samples: []*wire.InputSample{
				{ClientTick: 1, Payload: make([]byte, MaxActionPayload)}, {ClientTick: 2, Payload: make([]byte, MaxActionPayload)},
				{ClientTick: 3, Payload: make([]byte, MaxActionPayload)},
			},
		}}})},
	}
	for tick := range 240 * 5 {
		now := start.Add(time.Second * time.Duration(tick) / 240)
		for _, event := range traffic {
			if !s.acceptReceive(p, event, now) {
				t.Fatalf("default quota rejected a high-frequency stream at sample %d", tick)
			}
		}
	}
}
