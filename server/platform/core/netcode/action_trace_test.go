package netcode

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type traceTransport struct {
	faultTransport
	blocked bool
}

func (t *traceTransport) Send(id Connection, data []byte, delivery Delivery) (bool, error) {
	if t.blocked && delivery == Reliable {
		return false, nil
	}
	return t.faultTransport.Send(id, data, delivery)
}

func TestActionTraceMatchesTheReceiptThroughTransportBackpressure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "actions.jsonl")
	trace, err := OpenActionTrace(path, "trace-test")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = trace.Close() })
	if duplicate, err := OpenActionTrace(path, "trace-test"); err == nil {
		_ = duplicate.Close()
		t.Fatal("the trace replaced an existing capture")
	}
	transport := &traceTransport{faultTransport: faultTransport{
		incoming: make(chan TransportEvent, 8), outgoing: make(chan TransportEvent, 8),
	}}
	config := DefaultServerConfig(func(_ string, ticket []byte) (Admission, error) {
		return Admission{Principal: string(ticket)}, nil
	})
	config.ActionTrace = trace
	server, err := NewServer(transport, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	room, err := server.AddRoom("trace-room", RoomOptions{Config: DefaultRoomConfig(), NewWorld: makeTestWorld})
	if err != nil {
		t.Fatal(err)
	}
	poll := func() {
		t.Helper()
		if err := server.poll(time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	push := func(packet *wire.Packet) {
		transport.incoming <- TransportEvent{Kind: Message, Connection: 1, Data: packetBytes(packet)}
		poll()
	}
	transport.incoming <- TransportEvent{Kind: Connected, Connection: 1}
	push(&wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{Room: room.Name(), Version: ProtocolVersion, Ticket: []byte("unlogged-ticket")}}})
	advanceTest(t, room, 2)
	poll()
	push(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: room.Epoch(), Sequence: 1, IssuedTick: 2, Kind: 1}}})
	advanceTest(t, room, 1)
	transport.blocked = true
	poll()
	if server.peers[1].staged == nil {
		t.Fatal("the transport refusal did not retain the queued receipt")
	}
	transport.blocked = false
	poll()
	push(&wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: room.Epoch(), Sequence: 2, IssuedTick: 3}}})
	advanceTest(t, room, 1)
	poll()
	if err := trace.Close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	stages := map[uint64][]string{}
	var previous int64
	scanner := bufio.NewScanner(body)
	for scanner.Scan() {
		var row actionTraceLine
		if err := json.Unmarshal(scanner.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		if row.Stage == "summary" {
			continue
		}
		if row.Room != room.Name() || row.Epoch != room.Epoch() || row.Actor == 0 || row.TimeNS < previous {
			t.Fatalf("mismatched trace identity or time: %+v", row)
		}
		if row.Stage == "receipt_transport_accepted" {
			want := wire.ResultCode_RESULT_CODE_APPLIED
			if row.Sequence == 2 {
				want = wire.ResultCode_RESULT_CODE_REJECTED
			}
			if row.Code != want || row.Tick != Tick(row.Sequence+2) {
				t.Fatalf("unexpected authority receipt: %+v", row)
			}
		}
		previous = row.TimeNS
		stages[row.Sequence] = append(stages[row.Sequence], row.Stage)
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stages[1], []string{"received", "room_dequeued", "simulation_started", "simulation_finished", "ruled", "receipt_queued", "receipt_transport_accepted"}) ||
		!slices.Equal(stages[2], []string{"received", "room_dequeued", "ruled", "receipt_queued", "receipt_transport_accepted"}) {
		t.Fatalf("unexpected action stages: %v", stages)
	}
}
