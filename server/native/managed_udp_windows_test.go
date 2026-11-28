//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
	"github.com/kiroeko/astra-wanderer/server/wire"
	"google.golang.org/protobuf/proto"
)

func TestManagedClientUDP(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("set ASTRA_NATIVE_DLL and ASTRA_CLIENT_TEST_DLL or run server/test-network.ps1")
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
	transport, err := lib.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	if err := lib.SetTestConditions(35, 20, 1_200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.SetTestConditions(0, 0, 0) })

	var recordA, recordB bytes.Buffer
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 1
	roomA, err := server.AddRoom("arena-a", netcode.RoomOptions{
		Config: roomConfig, NewWorld: lib.NewArena, Record: &recordA,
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
		Config: roomConfig, NewWorld: lib.NewArena, Record: &recordB,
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
		t.Skip("run server/test-network.ps1 to test the real UDP client")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := lib.Listen("127.0.0.1:0", config.MaxConnections, true)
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
	newWorld := func([]byte) (netcode.World, error) { return &switchWorld{}, nil }
	var journal bytes.Buffer
	room, err := server.AddRoom("realtime", netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: newWorld, Record: &journal,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	cmd := exec.CommandContext(ctx, "dotnet", client, "realtime", address)
	output, clientErr := cmd.CombinedOutput()
	cancel()
	runErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || runErr != nil {
		t.Fatalf("custom room UDP: client=%v server=%v", clientErr, runErr)
	}
	metrics := room.Metrics()
	if transport.suppressed == 0 || metrics.PongReplies < 5 || metrics.ViewSamples != 1 || metrics.ViewFallbacks != 0 {
		t.Fatalf("app silence or view sampling was not exercised: suppressed=%d metrics=%+v", transport.suppressed, metrics)
	}
	var changes int
	end, err := netcode.Replay(bytes.NewReader(journal.Bytes()), newWorld, func(_ netcode.Tick, frame netcode.Frame) error {
		changes += len(frame.Events)
		return nil
	})
	stop, _ := room.State()
	if err != nil || end != stop || changes != 1 {
		t.Fatalf("custom room replay: ticks %d/%d, switch changes %d, err %v", end, stop, changes, err)
	}
}

// Deliver the first record change and then stop room messages on that link.
// The embedded endpoint continues sending and receiving transport traffic.
type silentRoomTransport struct {
	*Endpoint
	muted      netcode.Connection
	suppressed int
}

func (t *silentRoomTransport) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	if id == t.muted {
		t.suppressed++
		return true, nil
	}
	ok, err := t.Endpoint.Send(id, data, delivery)
	if t.muted == 0 && ok && delivery == netcode.Reliable {
		var packet wire.Packet
		if proto.Unmarshal(data, &packet) == nil && packet.GetRecords() != nil {
			t.muted = id
		}
	}
	return ok, err
}

const switchID netcode.ActorID = 1 << 31

type switchWorld struct{ open bool }

func (*switchWorld) TickRate() uint32 { return 60 }
func (*switchWorld) Close() error     { return nil }
func (w *switchWorld) InitialFrame() (netcode.Frame, error) {
	return w.frame(), nil
}

func (w *switchWorld) frame() netcode.Frame {
	var value byte
	if w.open {
		value = 1
	}
	return netcode.Frame{
		Actors:  []netcode.ActorState{{ID: switchID, X: 700}},
		Records: []netcode.RoomRecord{{Collection: "fixture", ID: "switch", Data: []byte{value}}},
	}
}

func (w *switchWorld) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	applied := make([]bool, len(input.Commands))
	var events []netcode.WorldEvent
	for i, cmd := range input.Commands {
		if cmd.Kind != 7 || w.open || cmd.View == nil {
			continue
		}
		actor, seen := cmd.ViewedActor(history, switchID, nil)
		record, tick, found := history.(netcode.RecordHistory).RecordAt(cmd.ViewTick, "fixture", "switch")
		if seen && actor.X == 700 && found && tick == cmd.ViewTick && bytes.Equal(record.Data, []byte{0}) {
			w.open = true
			applied[i] = true
			events = append(events, netcode.WorldEvent{Kind: 7, Source: cmd.Actor, Target: switchID})
		}
	}
	frame := w.frame()
	frame.CommandApplied, frame.Events = applied, events
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	return frame, nil
}
