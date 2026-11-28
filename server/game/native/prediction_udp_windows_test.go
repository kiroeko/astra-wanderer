//go:build windows && amd64

package native

import (
	"bytes"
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
	predictionRoom       = "room-predictions"
	predictionAction     = 36
	predictionEffect     = 71
	predictionFirstActor = 100
	predictionStepTag    = 21
)

type predictionWorld struct {
	actors    []netcode.ActorState
	nextActor netcode.ActorID
	echo      *netcode.PredictionOrigin
	record    []netcode.RoomRecord
}

func (*predictionWorld) TickRate() uint32 { return 60 }
func (*predictionWorld) Close() error     { return nil }

func (*predictionWorld) InitialFrame() (netcode.Frame, error) {
	return netcode.Frame{}, nil
}

func (w *predictionWorld) spawn(origin *netcode.PredictionOrigin) {
	w.actors = append(w.actors, netcode.ActorState{ID: w.nextActor, X: int32(w.nextActor), Origin: origin})
	w.nextActor++
}

func predictionNotice(origin *netcode.PredictionOrigin) netcode.WorldEvent {
	return netcode.WorldEvent{Kind: predictionEffect, Source: origin.Actor, Origin: origin}
}

func (w *predictionWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, step := range input.Inputs {
		if step.Actor == 1 && len(step.Payload) == 1 && step.Payload[0] == predictionStepTag {
			origin := step.PredictionOrigin(0)
			w.spawn(origin)
			frame.Events = append(frame.Events, predictionNotice(origin))
		}
	}
	for i, command := range input.Commands {
		if command.Kind != predictionAction || len(command.Payload) != 1 || len(input.Players) != 2 {
			continue
		}
		switch command.Payload[0] {
		case 1:
			origin := command.PredictionOrigin(0)
			w.spawn(origin)
			frame.Events = append(frame.Events, predictionNotice(origin))
			if command.Actor == 1 {
				w.echo = origin
				gated := command.PredictionOrigin(1)
				w.spawn(gated)
				notice := predictionNotice(gated)
				notice.AfterRecords = true
				w.record = []netcode.RoomRecord{{Collection: "predictions", ID: "stamp", Data: []byte{1}}}
				frame.Events = append(frame.Events, notice)
			}
		case 2, 6:
			if command.Actor != 1 || w.echo == nil {
				continue
			}
			// The same semantic effect can be reported by authority again at a later tick.
			frame.Events = append(frame.Events, predictionNotice(w.echo))
		case 4:
			if command.Actor != 1 || w.echo == nil {
				continue
			}
			w.actors = slices.DeleteFunc(w.actors, func(actor netcode.ActorState) bool { return *actor.Origin == *w.echo })
		case 5:
			if command.Actor != 1 {
				continue
			}
			w.spawn(command.PredictionOrigin(0))
		default:
			continue // Includes the explicitly rejected phase 3.
		}
		frame.CommandApplied[i] = true
	}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, MoveUnitsPerTick: 1})
	}
	frame.Actors = append(frame.Actors, w.actors...)
	frame.Records = w.record
	return frame, nil
}

type predictionWire struct {
	*gns.Endpoint
	seats                  map[netcode.Connection]uint32
	welcomes               [3]int
	heldReceipt            []byte
	firstReceiptReleased   bool
	bobSnapshotsDropped    int
	resumeSnapshotsDropped int
	resumeReceiptHeld      bool
	err                    error
}

func (w *predictionWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (accepted bool, err error) {
	defer func() {
		if err != nil && w.err == nil {
			w.err = err
		}
	}()
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	actor := w.seats[id]
	switch body := packet.GetBody().(type) {
	case *wire.Packet_Welcome:
		welcome := body.Welcome
		if id := welcome.GetActorId(); id < 1 || id > 2 || delivery != netcode.Reliable {
			return false, fmt.Errorf("unexpected prediction room welcome for actor %d", id)
		}
		accepted, err := w.Endpoint.Send(id, data, delivery)
		if accepted && err == nil {
			w.seats[id] = welcome.ActorId
			w.welcomes[welcome.ActorId]++
		}
		return accepted, err
	case *wire.Packet_Result:
		if delivery != netcode.Reliable {
			return false, fmt.Errorf("action receipt requested unreliable delivery")
		}
		if actor == 1 {
			switch body.Result.Sequence {
			case 1:
				if !w.firstReceiptReleased {
					w.heldReceipt = bytes.Clone(data)
					return true, nil
				}
			case 2:
				if !w.firstReceiptReleased && len(w.heldReceipt) != 0 {
					sent, err := w.Endpoint.Send(id, w.heldReceipt, netcode.Reliable)
					if !sent || err != nil {
						return false, err
					}
					w.heldReceipt = nil
					w.firstReceiptReleased = true
				}
			case 5:
				if w.welcomes[1] == 1 {
					w.resumeReceiptHeld = true
					return true, nil
				}
			}
		}
	case *wire.Packet_Snapshot:
		if actor == 2 && !w.firstReceiptReleased && hasPredictionActor(body.Snapshot, 2, 1) {
			w.bobSnapshotsDropped++
			return true, nil
		}
		if actor == 1 && hasPredictionActor(body.Snapshot, 1, 5) {
			w.resumeSnapshotsDropped++
			return true, nil
		}
	}
	return w.Endpoint.Send(id, data, delivery)
}

func hasPredictionActor(snapshot *wire.Snapshot, actor uint32, sequence uint64) bool {
	return slices.ContainsFunc(snapshot.Actors, func(value *wire.Actor) bool {
		origin := value.GetPredictionOrigin()
		return origin.GetActorId() == actor && origin.GetStream() == wire.InputOriginStream_INPUT_ORIGIN_STREAM_ACTION &&
			origin.GetSequence() == sequence
	})
}

func TestManagedRoomPredictionsUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test predictions over real UDP")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &predictionWire{Endpoint: endpoint, seats: make(map[netcode.Connection]uint32)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 2
	room, err := server.AddRoom(predictionRoom, netcode.RoomOptions{
		Config: roomConfig,
		NewWorld: func([]byte) (netcode.World, error) {
			return &predictionWorld{nextActor: predictionFirstActor}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, predictionRoom, address).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.err != nil {
		t.Fatalf("room predictions over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.err)
	}
	if transport.welcomes != [3]int{0, 2, 1} || !transport.firstReceiptReleased || transport.bobSnapshotsDropped == 0 ||
		!transport.resumeReceiptHeld || transport.resumeSnapshotsDropped == 0 {
		t.Fatalf("prediction fixture did not exercise all reorder and reconnect paths: welcomes=%v receipt=%v other-view=%d resume-receipt=%v resume-view=%d",
			transport.welcomes, transport.firstReceiptReleased, transport.bobSnapshotsDropped, transport.resumeReceiptHeld, transport.resumeSnapshotsDropped)
	}
}
