//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const (
	eventDeliveryRoom   = "event-delivery"
	eventDeliveryAction = 33
	eventDeliveryRounds = 4
)

type eventDeliveryWorld struct{ round byte }

func (*eventDeliveryWorld) Close() error     { return nil }
func (*eventDeliveryWorld) TickRate() uint32 { return 60 }
func (*eventDeliveryWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 1024, Radius: 1}
}

func (w *eventDeliveryWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Records: w.records()}, nil
}

func (w *eventDeliveryWorld) records() []netcode.RoomRecord {
	return []netcode.RoomRecord{{Collection: "fixture", ID: "delivery", Data: []byte{w.round}}}
}

func (w *eventDeliveryWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, X: int32(player.Actor-1) * 4096})
	}
	for i, command := range input.Commands {
		if command.Actor != 1 || command.Kind != eventDeliveryAction || len(command.Payload) != 1 ||
			command.Payload[0] != w.round+1 || w.round == eventDeliveryRounds || len(input.Players) != 2 {
			continue
		}
		w.round++
		frame.CommandApplied[i] = true
		notices := []netcode.WorldEvent{
			{Kind: 1},
			{Kind: 2, Area: &netcode.EventPosition{}, Unreliable: true},
			{Kind: 3, AfterRecords: true},
			{Kind: 4, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{2}}, Unreliable: true},
		}
		for j := range notices {
			notices[j].Source = command.Actor
			notices[j].Value = int32(w.round)
			notices[j].Payload = []byte{w.round, byte(notices[j].Kind)}
		}
		frame.Events = append(frame.Events, notices...)
	}
	frame.Records = w.records()
	return frame, nil
}

// Keep the real GNS connection for every send except the one deliberate
// congestion result. Count application attempts separately from test injections.
type eventDeliveryWire struct {
	*gns.Endpoint
	actors   map[netcode.Connection]uint32
	welcomes [3]int
	attempts [eventDeliveryRounds + 1][3][5]int
	oldAlice []byte
	injected int
	err      error
}

func (t *eventDeliveryWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (ok bool, err error) {
	defer func() {
		if err != nil && t.err == nil {
			t.err = err
		}
	}()
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		if welcome.ActorId < 1 || welcome.ActorId > 2 {
			return false, fmt.Errorf("unexpected welcome actor %d", welcome.ActorId)
		}
		accepted, err := t.Endpoint.Send(id, data, delivery)
		if accepted && err == nil {
			t.actors[id] = welcome.ActorId
			t.welcomes[welcome.ActorId]++
		}
		return accepted, err
	}
	events := packet.GetEvents()
	if events == nil {
		return t.Endpoint.Send(id, data, delivery)
	}
	actor := t.actors[id]
	if actor == 0 || len(events.Items) != 1 {
		return false, fmt.Errorf("unexpected event batch for actor %d: %v", actor, events)
	}
	item := events.Items[0]
	kind, round := item.Kind, item.Value
	if round < 1 || round > eventDeliveryRounds || kind < 1 || kind > 4 || item.Index != kind-1 ||
		(kind == 2 && actor != 1) || (kind == 4 && actor != 2) ||
		(delivery == netcode.Unreliable) != (kind == 2 || kind == 4) || (events.AfterRecordsTick != nil) != (kind == 3) {
		return false, fmt.Errorf("unexpected event delivery for actor %d: %v, class %v", actor, events, delivery)
	}
	t.attempts[round][actor][kind]++
	if round == 2 && kind == 2 {
		return false, nil
	}
	accepted, err := t.Endpoint.Send(id, data, delivery)
	if !accepted || err != nil || kind != 2 {
		return accepted, err
	}
	switch round {
	case 1:
		t.oldAlice = slices.Clone(data)
	case 3:
		for _, repeated := range [][]byte{data, t.oldAlice} {
			if len(repeated) == 0 {
				return false, fmt.Errorf("missing prior event to inject")
			}
			accepted, err := t.Endpoint.Send(id, repeated, netcode.Unreliable)
			if err != nil || !accepted {
				return false, fmt.Errorf("could not inject repeat, accepted=%t, error=%v", accepted, err)
			}
			t.injected++
		}
	}
	return true, nil
}

func TestManagedWorldEventDeliveryUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test event delivery over real UDP")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &eventDeliveryWire{Endpoint: endpoint, actors: make(map[netcode.Connection]uint32)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 2
	room, err := server.AddRoom(eventDeliveryRoom, netcode.RoomOptions{
		Config:   roomConfig,
		NewWorld: func([]byte) (netcode.World, error) { return &eventDeliveryWorld{}, nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, eventDeliveryRoom, address).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.err != nil {
		t.Fatalf("event delivery over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.err)
	}
	for round := 1; round <= eventDeliveryRounds; round++ {
		if transport.attempts[round][1] != [5]int{0, 1, 1, 1, 0} || transport.attempts[round][2] != [5]int{0, 1, 0, 1, 1} {
			t.Fatalf("unexpected sends or retries in round %d: %#v", round, transport.attempts[round])
		}
	}
	if transport.welcomes != [3]int{0, 2, 1} || transport.injected != 2 {
		t.Fatalf("expected both seats, one resume and two injected packets, got welcomes=%v injections=%d", transport.welcomes, transport.injected)
	}
}
