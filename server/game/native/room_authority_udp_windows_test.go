//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const authorityFixtureRoom = "room-authority"

type authorityFixtureWorld struct {
	locked bool
}

func (*authorityFixtureWorld) Close() error     { return nil }
func (*authorityFixtureWorld) TickRate() uint32 { return 60 }
func (w *authorityFixtureWorld) InitialFrame() (netcode.Frame, error) {
	return w.Step(netcode.TickInput{}, nil)
}
func (w *authorityFixtureWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, player := range input.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: player.Actor, Data: []byte{8, 5}})
	}
	for i, command := range input.Commands {
		switch {
		case command.Kind == 41:
			w.locked = true
			frame.CommandApplied[i] = true
		case command.Kind == 42 && len(command.Payload) == 4:
			id := netcode.ActorID(binary.BigEndian.Uint32(command.Payload))
			if slices.ContainsFunc(input.Players, func(player netcode.PlayerInput) bool { return player.Actor == id }) {
				frame.KickActors = []netcode.ActorID{id}
				frame.Events = []netcode.WorldEvent{{Kind: 17, Target: id}}
				frame.CommandApplied[i] = true
			}
		}
	}
	gate := "false"
	if w.locked {
		gate = "true"
	}
	frame.Records = []netcode.RoomRecord{{Collection: "fixture", ID: "gate", Data: []byte(gate)}}
	return frame, nil
}

func TestManagedRoomJoinPolicyAndWorldKickOverGNS(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test room authority over real UDP")
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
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
	factory := func([]byte) (netcode.World, error) { return &authorityFixtureWorld{}, nil }
	var journal bytes.Buffer
	var committed, verified atomic.Int64
	left := make(chan netcode.SeatLifecycleEvent, 4)
	plugin := &netcode.RoomPlugin{Name: "policy", New: func(netcode.RoomPluginContext) (netcode.RoomPluginHooks, error) {
		return netcode.RoomPluginHooks{
			JoinDenialReasons: []string{"match_locked", "seat_locked"},
			Authorize: func(attempt netcode.RoomJoinAttempt) netcode.RoomJoinDecision {
				gate, found := attempt.Authority.Record("fixture", "gate")
				if !found || attempt.Authority.Tick+1 != attempt.Tick {
					panic("join policy missed the last committed room frame")
				}
				if string(gate.Data) != "true" {
					return netcode.RoomJoinDecision{Allow: true}
				}
				gate.Data[0] = 'X'
				again, _ := attempt.Authority.Record("fixture", "gate")
				if string(again.Data) != "true" {
					panic("join policy could mutate authority records")
				}
				if attempt.Resuming {
					actor, found := attempt.Authority.Actor(attempt.Actor)
					if !found || len(actor.Data) != 2 || actor.Data[1] != 5 {
						panic("resume policy missed current actor")
					}
					actor.Data[1] = 99
					again, _ := attempt.Authority.Actor(attempt.Actor)
					if again.Data[1] != 5 {
						panic("join policy could mutate authority actor data")
					}
					verified.Add(1)
					return netcode.RoomJoinDecision{Reason: "seat_locked"}
				}
				switch attempt.Principal {
				case "late":
					return netcode.RoomJoinDecision{Reason: "match_locked"}
				case "private":
					return netcode.RoomJoinDecision{Reason: "private_secret"}
				}
				return netcode.RoomJoinDecision{Allow: true}
			},
		}, nil
	}}
	room, err := server.AddRoom(authorityFixtureRoom, netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: factory, Record: &journal, Ruleset: "room-authority/v1",
		Plugins: []*netcode.RoomPlugin{plugin},
		CommitEvents: func(_ context.Context, batch netcode.RoomEvents) error {
			for _, event := range batch.Events {
				if !slices.ContainsFunc(batch.Members, func(member netcode.RoomMember) bool { return member.Actor == event.Target }) {
					return errors.New("seat was removed before its authority effect committed")
				}
			}
			committed.Add(1)
			return nil
		},
		ObserveSeats: func(event netcode.SeatLifecycleEvent) {
			if event.Kind == netcode.SeatLeft && event.Reason == netcode.SeatWorldKick {
				left <- event
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	tickets, err := room.ReserveSeats(ctx, []netcode.Admission{
		{Principal: "captain"}, {Principal: "target"}, {Principal: "late"}, {Principal: "private"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{client, authorityFixtureRoom, fmt.Sprintf("127.0.0.1:%d", endpoint.Port())}
	for _, ticket := range tickets {
		args = append(args, base64.StdEncoding.EncodeToString(ticket.Ticket[:]))
	}
	output, fixtureErr := exec.CommandContext(ctx, "dotnet", args...).CombinedOutput()
	if fixtureErr != nil {
		t.Fatalf("managed room fixture failed: %v\n%s", fixtureErr, output)
	}
	t.Logf("%s", output)
	select {
	case event := <-left:
		if event.Principal != "target" || event.Sequence != 2 || event.Link != 1 {
			t.Fatalf("unexpected kick lifecycle: %+v", event)
		}
	case <-ctx.Done():
		t.Fatal("kick did not trigger a terminal seat observation")
	}
	view := room.Membership(1)
	if !slices.ContainsFunc(view.Changes, func(change netcode.RoomMembershipChanges) bool {
		return len(change.Leaves) == 1 && change.Leaves[0].Principal == "target"
	}) {
		t.Fatalf("kick was not published in the authority membership history: %+v", view)
	}
	cancel()
	if err := <-run; err != nil || room.Err() != nil || committed.Load() != 1 || verified.Load() != 1 {
		t.Fatalf("unexpected authority outcome: server=%v room=%v commits=%d resume checks=%d", err, room.Err(), committed.Load(), verified.Load())
	}
	kicks := 0
	_, err = netcode.Replay(bytes.NewReader(journal.Bytes()), factory, func(_ netcode.Tick, frame netcode.Frame) error {
		kicks += len(frame.KickActors)
		return nil
	})
	if err != nil || kicks != 1 {
		t.Fatalf("recorded kick did not replay once: kicks=%d err=%v", kicks, err)
	}
}
