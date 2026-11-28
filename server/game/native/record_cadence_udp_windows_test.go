//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	cadenceRoom     = "record-cadence"
	cadenceInterval = 6
	cadenceAction   = 32
	cadenceNotice   = 1
	cadenceFenced   = 2
)

type cadenceWorld struct {
	requests chan<- byte
	phase    byte
	value    byte
}

func (*cadenceWorld) TickRate() uint32 { return 60 }
func (*cadenceWorld) Close() error     { return nil }

func (w *cadenceWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{Records: w.records()}, nil
}

func (w *cadenceWorld) records() []netcode.RoomRecord {
	return []netcode.RoomRecord{{Collection: "fixture", ID: "cadence", Data: []byte{w.value}}}
}

func (w *cadenceWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor})
	}
	for i, command := range input.Commands {
		if command.Kind != cadenceAction || w.phase == 5 || len(command.Payload) != 1 || command.Payload[0] != w.phase+1 {
			continue
		}
		w.phase++
		frame.CommandApplied[i] = true
		switch w.phase {
		case 1, 3, 5:
			w.value++
			frame.Events = append(frame.Events,
				netcode.WorldEvent{Kind: cadenceNotice, Source: command.Actor, Value: int32(w.value)},
				netcode.WorldEvent{Kind: cadenceFenced, Source: command.Actor, Value: int32(w.value), AfterRecords: true})
		case 2, 4:
			// The test host will request publication or enable the periodic
			// scheduler once the client has observed the paused state.
			w.requests <- w.phase
		}
	}
	frame.Records = w.records()
	return frame, nil
}

func TestManagedRecordCadenceUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test record publication over real UDP")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(endpoint, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	configRoom := netcode.DefaultRoomConfig()
	configRoom.MaxPlayers = 1
	configRoom.RecordIntervalTicks = 0
	requests := make(chan byte, 2)
	room, err := server.AddRoom(cadenceRoom, netcode.RoomOptions{
		Config: configRoom,
		NewWorld: func([]byte) (netcode.World, error) {
			return &cadenceWorld{requests: requests}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	controls := make(chan error, 1)
	go func() {
		wait := func(phase byte, control func() error) error {
			select {
			case request := <-requests:
				if request != phase {
					return fmt.Errorf("control request %d, want %d", request, phase)
				}
				return control()
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if err := wait(2, func() error { return room.PublishRecordsNow(ctx) }); err != nil {
			controls <- err
			return
		}
		controls <- wait(4, func() error { return room.SetRecordInterval(ctx, cadenceInterval) })
	}()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, cadenceRoom, address).CombinedOutput()
	cancel()
	serverErr, controlErr := <-run, <-controls
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || controlErr != nil {
		t.Fatalf("record publication over UDP: client=%v server=%v room=%v controls=%v", clientErr, serverErr, room.Err(), controlErr)
	}
}
