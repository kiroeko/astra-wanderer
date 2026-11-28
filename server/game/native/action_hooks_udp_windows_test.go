//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

type actionHookUDPWorld struct{}

func (actionHookUDPWorld) Close() error     { return nil }
func (actionHookUDPWorld) TickRate() uint32 { return netcode.DefaultRoomConfig().TicksPerSecond }
func (actionHookUDPWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{}, nil
}
func (actionHookUDPWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands)), CommandResponses: make([][]byte, len(input.Commands))}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	for i, command := range input.Commands {
		frame.CommandApplied[i] = true
		frame.CommandResponses[i] = bytes.Clone(command.Payload)
	}
	return frame, nil
}

func TestActionHooksOverGNS(t *testing.T) {
	sockets := testSockets(t)
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	transport, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	defer server.Close()
	var journal bytes.Buffer
	var priorCalls atomic.Int32
	observed := make(chan netcode.ActionHookResult, 2)
	factory := func([]byte) (netcode.World, error) { return actionHookUDPWorld{}, nil }
	room, err := server.AddRoom("action-hooks", netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: factory, Record: &journal, Ruleset: "actions/v1",
		Actions: []netcode.ActionRegistration{{Kind: 9, PayloadBytes: []int{1},
			Before: func(_ context.Context, request netcode.ActionHookRequest, payload []byte) ([]byte, bool) {
				priorCalls.Add(1)
				if request.Caller.Principal != "hook-fixture" || payload[0] == 0 {
					return nil, false
				}
				return []byte{8}, true
			}, After: func(_ context.Context, result netcode.ActionHookResult) { observed <- result },
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	client, connection, err := sockets.Dial(fmt.Sprintf("127.0.0.1:%d", transport.Port()), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	waitForUDP(t, ctx, client, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Connected }, func(*wire.Packet) bool { return true })
	sendUDP(t, client, connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
		Room: "action-hooks", Version: netcode.ProtocolVersion, Ticket: []byte("hook-fixture"),
	}}})
	message := func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message }
	welcome := waitForUDP(t, ctx, client, message, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil }).GetWelcome()
	request := func(sequence uint64, payload byte) *wire.ActionResult {
		sendUDP(t, client, connection, &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{
			Epoch: welcome.Baseline.Epoch, Sequence: sequence, Kind: 9, IssuedTick: welcome.Baseline.Tick, Payload: []byte{payload},
		}}})
		return waitForUDP(t, ctx, client, message, func(packet *wire.Packet) bool {
			return packet.GetResult().GetSequence() == sequence
		}).GetResult()
	}
	applied := request(1, 2)
	if applied.Code != wire.ResultCode_RESULT_CODE_APPLIED || !bytes.Equal(applied.Payload, []byte{8}) {
		t.Fatalf("rewritten action not applied: %v", applied)
	}
	rejected := request(2, 0)
	if rejected.Code != wire.ResultCode_RESULT_CODE_REJECTED || len(rejected.Payload) != 0 {
		t.Fatalf("denied action reached simulation: %v", rejected)
	}
	cached := request(1, 7)
	if cached.Tick != applied.Tick || !bytes.Equal(cached.Payload, []byte{8}) || priorCalls.Load() != 2 {
		t.Fatalf("retransmission did not preserve the original receipt: %v, calls=%d", cached, priorCalls.Load())
	}
	for index, expected := range []*wire.ActionResult{applied, rejected} {
		select {
		case result := <-observed:
			if result.Caller.Actor != netcode.ActorID(welcome.ActorId) || result.Sequence != uint64(index+1) ||
				result.Tick != netcode.Tick(expected.Tick) || result.Code != expected.Code || !bytes.Equal(result.Reply, expected.Payload) {
				t.Fatalf("post-commit observation differed from the wire receipt: %+v", result)
			}
		case <-ctx.Done():
			t.Fatalf("action observer: %v", ctx.Err())
		}
	}
	cancel()
	if err := <-run; err != nil {
		t.Fatal(err)
	}
	if err := room.Err(); err != nil {
		t.Fatal(err)
	}
	var recordedReplies int
	if _, err := netcode.Replay(bytes.NewReader(journal.Bytes()), factory, func(_ netcode.Tick, frame netcode.Frame) error {
		recordedReplies += len(frame.CommandResponses)
		return nil
	}); err != nil || recordedReplies != 1 {
		t.Fatalf("replay had %d world replies, error: %v", recordedReplies, err)
	}
}
