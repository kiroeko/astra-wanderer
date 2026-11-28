//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestManagedClientUDP(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("set ASTRA_NATIVE_DLL and ASTRA_CLIENT_TEST_DLL or run server/scripts/test-network.ps1")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if string(ticket) != "player" {
			return netcode.Admission{}, errors.New("invalid test ticket")
		}
		return netcode.Admission{Principal: "player"}, nil
	})

	sockets := testSockets(t)
	transport, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	if err := sockets.SetTestConditions(35, 20, 1_200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sockets.SetTestConditions(0, 0, 0) })

	var recordA, recordB bytes.Buffer
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 1
	roomAConfig := roomConfig
	roomAConfig.TicksPerSecond = 30
	roomA, err := server.AddRoom("arena-a", netcode.RoomOptions{
		Config: roomAConfig, NewWorld: lib.NewArena, Record: &recordA, RecordQueueSize: 64, Ruleset: ArenaRuleset,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	for {
		tick, _ := roomA.State()
		if tick > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not start advancing")
		case <-time.After(5 * time.Millisecond):
		}
	}
	roomB, err := server.AddRoom("arena-b", netcode.RoomOptions{
		Config: roomConfig, NewWorld: lib.NewArena, Record: &recordB, Ruleset: ArenaRuleset,
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.Port() == 0 {
		t.Fatal("transport returned port zero")
	}
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	cmd := exec.CommandContext(ctx, "dotnet", client, "udp", address)
	output, clientErr := cmd.CombinedOutput()
	if clientErr == nil {
		if err := server.RemoveRoom("arena-b"); err != nil || !roomB.Closed() {
			t.Fatalf("remove a running room: %v", err)
		}
		newRoom, err := server.AddRoom("arena-b", netcode.RoomOptions{Config: roomConfig, NewWorld: lib.NewArena})
		if err != nil {
			t.Fatal(err)
		}
		if newRoom.Epoch() == roomB.Epoch() {
			t.Fatal("replacement reused the old room epoch")
		}
	}
	cancel()
	runErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || runErr != nil {
		t.Fatalf("cross-language UDP failed: client=%v server=%v", clientErr, runErr)
	}
	var hitsA, hitsB, appliedA int
	stopA, _ := roomA.State()
	stopB, _ := roomB.State()
	a, err := netcode.Replay(bytes.NewReader(recordA.Bytes()), lib.NewArena, func(_ netcode.Tick, frame netcode.Frame) error {
		for _, applied := range frame.CommandApplied {
			if applied {
				appliedA++
			}
		}
		for _, event := range frame.Events {
			if event.Kind == 2 && event.Source < ArenaNPC {
				hitsA++
			}
		}
		return nil
	})
	if err != nil || a != stopA || hitsA != 1 || appliedA != 3 {
		t.Fatalf("room A replay tick=%d/%d, hits=%d, commands=%d, error=%v", a, stopA, hitsA, appliedA, err)
	}
	index, err := netcode.BuildReplayIndex(bytes.NewReader(recordA.Bytes()), int64(recordA.Len()),
		netcode.ReplayRulesets{ArenaRuleset: lib.NewArena}, 7)
	if err != nil {
		t.Fatalf("index the live native replay: %v", err)
	}
	first := stopA / 2
	verified := netcode.Tick(0)
	err = index.ReadRange(first, stopA, func(tick netcode.Tick, _ netcode.Frame) error {
		if tick != first+verified {
			t.Fatalf("native replay seek skipped tick %d", first+verified)
		}
		verified++
		return nil
	})
	if err != nil || verified != stopA-first+1 {
		t.Fatalf("seek restored %d frames through tick %d: %v", verified, stopA, err)
	}
	b, err := netcode.Replay(bytes.NewReader(recordB.Bytes()), lib.NewArena, func(_ netcode.Tick, frame netcode.Frame) error {
		for _, event := range frame.Events {
			if event.Kind == 2 && event.Source < ArenaNPC {
				hitsB++
			}
		}
		return nil
	})
	if err != nil || b != stopB || hitsB != 0 {
		t.Fatalf("room B replay tick=%d/%d, hits=%d, error=%v", b, stopB, hitsB, err)
	}
	t.Logf("replayed all %d and %d native ticks, with exactly one melee hit", a, b)
}

func TestManagedRealtimeRoom(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test the real UDP client")
	}
	sockets := testSockets(t)
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &silentRoomTransport{Endpoint: endpoint}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	defer server.Close()
	schemaPath, err := filepath.Abs("../../../network/examples/switch.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	definition, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := netcode.ParseStateSchema(definition)
	if err != nil {
		t.Fatal(err)
	}
	newWorld := func(initial []byte) (netcode.World, error) {
		schema, err := netcode.ParseStateSchema(initial)
		if err != nil {
			return nil, err
		}
		world := &switchWorld{}
		world.gate.Label = "北门"
		world.bound, err = schema.Bind("north", 0, &world.gate)
		return world, err
	}
	var journal bytes.Buffer
	room, err := server.AddRoom("realtime", netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: newWorld, Record: &journal, Ruleset: "switch/v1", Initial: definition,
		StateSchemas: []*netcode.StateSchema{contract},
		Actions: []netcode.ActionRegistration{
			{Kind: 7, Validate: func(caller netcode.RoomMember, payload []byte) bool {
				return caller.Principal == "player" && len(payload) == 0
			}},
			{Kind: 8, Validate: func(caller netcode.RoomMember, payload []byte) bool {
				return caller.Principal == "player" && len(payload) == 1
			}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	cmd := exec.CommandContext(ctx, "dotnet", client, "realtime", address, schemaPath)
	output, clientErr := cmd.CombinedOutput()
	cancel()
	runErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || runErr != nil {
		t.Fatalf("custom room UDP: client=%v server=%v", clientErr, runErr)
	}
	metrics := room.Metrics()
	if transport.suppressed == 0 || !transport.withheldReply || !transport.withheldAction || metrics.PongReplies < 5 || metrics.ViewSamples < 1 {
		t.Fatalf("app silence or view sampling was not exercised: suppressed=%d reply=%v action=%v metrics=%+v",
			transport.suppressed, transport.withheldReply, transport.withheldAction, metrics)
	}
	var changes, replies, switchCommands int
	var consumed byte
	end, err := netcode.Replay(bytes.NewReader(journal.Bytes()), newWorld, func(_ netcode.Tick, frame netcode.Frame) error {
		changes += len(frame.Events)
		for _, response := range frame.CommandResponses {
			if len(response) != 0 {
				replies++
			}
			if bytes.Equal(response, []byte("opened")) {
				switchCommands++
			}
		}
		for _, record := range frame.Records {
			if record.ID == "inputs" {
				consumed = record.Data[0]
			}
		}
		return nil
	})
	stop, _ := room.State()
	if err != nil || end != stop || changes != 1 || switchCommands != 1 || replies != 5 || consumed != 6 {
		t.Fatalf("custom room replay: ticks %d/%d, switch changes %d, switch commands %d, replies %d, input count %d, err %v",
			end, stop, changes, switchCommands, replies, consumed, err)
	}
}

// Deliver the first record change and then stop room messages on that link.
// The embedded endpoint continues sending and receiving transport traffic.
type silentRoomTransport struct {
	*gns.Endpoint
	muted          netcode.Connection
	suppressed     int
	withheldReply  bool
	withheldAction bool
}

// Hold one request until the resumed client resends it with its original tick.
func (t *silentRoomTransport) Read() (netcode.TransportEvent, bool, error) {
	for {
		event, ok, err := t.Endpoint.Read()
		if !ok || err != nil || event.Connection != t.muted || event.Kind != netcode.Message || event.Unreliable {
			return event, ok, err
		}
		var packet wire.Packet
		if proto.Unmarshal(event.Data, &packet) != nil {
			return event, ok, err
		}
		action := packet.GetAction()
		if action.GetKind() != 8 || !bytes.Equal(action.GetPayload(), []byte{11}) {
			return event, ok, err
		}
		t.withheldAction = true
	}
}

func (t *silentRoomTransport) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	if id == t.muted {
		t.suppressed++
		return true, nil
	}
	var packet wire.Packet
	if t.muted != 0 || delivery != netcode.Reliable || proto.Unmarshal(data, &packet) != nil {
		return t.Endpoint.Send(id, data, delivery)
	}
	if !t.withheldReply && bytes.Equal(packet.GetResult().GetPayload(), []byte("opened")) {
		t.withheldReply = true
		return true, nil
	}
	ok, err := t.Endpoint.Send(id, data, delivery)
	if ok {
		for _, record := range packet.GetRecords().GetUpserts() {
			if record.Key.Id == "switch" && bytes.Equal(record.Data, []byte{1}) {
				t.muted = id
			}
		}
	}
	return ok, err
}

const switchID netcode.ActorID = 1 << 31

type switchWorld struct {
	open   bool
	inputs byte
	bound  *netcode.BoundState
	gate   struct {
		Open  bool
		Angle float64
		Uses  int64
		Label string
		Hint  *string
	}
}

func (*switchWorld) TickRate() uint32                       { return 60 }
func (*switchWorld) Close() error                           { return nil }
func (w *switchWorld) InitialFrame() (netcode.Frame, error) { return w.frame() }

func (w *switchWorld) frame() (netcode.Frame, error) {
	var value byte
	if w.open {
		value = 1
	}
	w.gate.Open, w.gate.Angle, w.gate.Uses = w.open, float64(w.inputs)*10, int64(w.inputs)
	w.gate.Hint = nil
	if w.inputs == 1 {
		hint := "hold"
		w.gate.Hint = &hint
	}
	frame := netcode.Frame{
		Actors: []netcode.ActorState{{ID: switchID, X: 700}},
		Records: []netcode.RoomRecord{
			{Collection: "fixture", ID: "switch", Data: []byte{value}},
			{Collection: "fixture", ID: "inputs", Data: []byte{w.inputs}},
		},
	}
	var err error
	frame.Records, err = w.bound.AppendRecords(frame.Records)
	return frame, err
}

func (w *switchWorld) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	if len(input.Inputs) > 1 {
		return netcode.Frame{}, errors.New("exceeded the room's one-input-per-tick budget")
	}
	for _, sample := range input.Inputs {
		w.inputs++
		if sample.Sequence != uint64(w.inputs) || sample.ClientTick != 1000+netcode.Tick(w.inputs) ||
			!bytes.Equal(sample.Payload, []byte{w.inputs}) {
			return netcode.Frame{}, errors.New("fixed-step input order, tick or payload changed")
		}
	}
	applied := make([]bool, len(input.Commands))
	var replies [][]byte
	if len(input.Commands) != 0 {
		replies = make([][]byte, len(input.Commands))
	}
	var events []netcode.WorldEvent
	for i, cmd := range input.Commands {
		if cmd.Kind == 8 && len(cmd.Payload) == 1 {
			applied[i], replies[i] = true, []byte{0x5a, cmd.Payload[0]}
			continue
		}
		if cmd.Kind != 7 || w.open || cmd.View == nil {
			continue
		}
		actor, seen := cmd.ViewedActor(history, switchID, nil)
		record, tick, found := history.(netcode.RecordHistory).RecordAt(cmd.ViewTick, "fixture", "switch")
		if seen && actor.X == 700 && found && tick == cmd.ViewTick && bytes.Equal(record.Data, []byte{0}) {
			w.open = true
			applied[i] = true
			replies[i] = []byte("opened")
			events = append(events, netcode.WorldEvent{Kind: 7, Source: cmd.Actor, Target: switchID})
		}
	}
	frame, err := w.frame()
	if err != nil {
		return netcode.Frame{}, err
	}
	frame.CommandApplied, frame.CommandResponses, frame.Events = applied, replies, events
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	return frame, nil
}
