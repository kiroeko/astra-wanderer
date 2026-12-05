//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func expeditionLibrary(t *testing.T) *Library {
	t.Helper()
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL or run server/scripts/test_postgresql.py")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func testSockets(t *testing.T) *gns.Library {
	t.Helper()
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL to run UDP integration tests")
	}
	lib, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func expeditionTestMap(t *testing.T) []byte {
	t.Helper()
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	initial, err := layouts[0].RoomInitial()
	if err != nil {
		t.Fatal(err)
	}
	return initial
}

func TestExpeditionUsesConfiguredSeatCapacityAndStableGuardIDs(t *testing.T) {
	lib := expeditionLibrary(t)
	for _, seats := range []int{3, 12, netcode.MaxRoomPlayers} {
		t.Run(fmt.Sprint(seats), func(t *testing.T) {
			layout := residencyLayout(0)
			layout.Guards = append(layout.Guards, exploration.Point{X: 1_220, Z: 850})
			e := residencyWorld(t, lib, layout)
			config := netcode.DefaultRoomConfig()
			config.TicksPerSecond = 30
			config.MaxPlayers = seats
			config.MaxActors = seats + len(layout.Guards)
			if err := e.ConfigureRoom(config); err != nil {
				t.Fatal(err)
			}
			var input netcode.TickInput
			for index := range seats {
				id := netcode.ActorID(index + 1)
				input.Seats = append(input.Seats, netcode.SeatChange{Actor: id, Join: true,
					Initial: []byte(`{"spawn":{"x":900,"z":500}}`)})
				input.Players = append(input.Players, netcode.PlayerInput{Actor: id, Observing: true})
			}
			frame := residencyStep(t, e, input)
			if len(frame.Actors) != seats+len(layout.Guards) || e.TickRate() != config.TicksPerSecond {
				t.Fatalf("configured seats and rate did not reach the runtime: %d actors, %d Hz", len(frame.Actors), e.TickRate())
			}
			residencyActor(t, frame, ArenaNPC)
			residencyActor(t, frame, ArenaNPC+1)
			last := input.Players[seats-1].Actor
			fighter := residencyActor(t, frame, last)
			payload := binary.LittleEndian.AppendUint32(nil, fighter.MotionRevision)
			payload = binary.LittleEndian.AppendUint32(payload, 1)
			payload = binary.LittleEndian.AppendUint32(payload, 0)
			input.Seats = nil
			input.Commands = []netcode.Command{{Actor: last, Kind: ExpeditionBow, Payload: payload}}
			frame = residencyStep(t, e, input)
			if !slices.Equal(frame.CommandApplied, []bool{true}) {
				t.Fatalf("the last configured seat could not launch a projectile: %v", frame.CommandApplied)
			}
			input.Tick = e.tick + 1
			input.Seats = []netcode.SeatChange{{Actor: last + 1, Join: true}}
			input.Commands = nil
			if _, err := e.Step(input, nil); err == nil {
				t.Fatal("a seat beyond the configured capacity was admitted")
			}
		})
	}
}

func TestExpeditionCopiesSynchronizedMeleeBeyondSixtyFourEvents(t *testing.T) {
	const seats = netcode.MaxRoomPlayers
	layout := residencyLayout(0)
	e := residencyWorld(t, expeditionLibrary(t), layout)
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers, config.MaxActors = seats, seats+len(layout.Guards)
	eventBudget, err := ExpeditionEventBudget(seats, config.MaxActors, &layout)
	if err != nil {
		t.Fatal(err)
	}
	config.MaxEventsPerTick = eventBudget
	if err := e.ConfigureRoom(config); err != nil {
		t.Fatal(err)
	}
	input := netcode.TickInput{Tick: 1}
	for seat := range seats {
		id := netcode.ActorID(seat + 1)
		input.Seats = append(input.Seats, netcode.SeatChange{Actor: id, Join: true,
			Initial: []byte(`{"spawn":{"x":900,"z":500}}`)})
		input.Players = append(input.Players, netcode.PlayerInput{Actor: id, Observing: true})
	}
	frame := residencyStep(t, e, input)
	history := make(expeditionHistory, len(frame.Actors))
	for _, actor := range frame.Actors {
		history[actor.ID] = actor
	}
	input.Seats = nil
	input.Tick++
	for _, player := range input.Players {
		payload := binary.LittleEndian.AppendUint32(nil, history[player.Actor].MotionRevision)
		payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
		input.Commands = append(input.Commands, netcode.Command{Actor: player.Actor, Kind: ArenaMelee, Payload: payload, ViewTick: 1})
	}
	frame, err = e.Step(input, history)
	if err != nil || len(frame.CommandApplied) != seats || slices.Contains(frame.CommandApplied, false) {
		t.Fatalf("synchronized windups were not accepted: %v, %v", frame.CommandApplied, err)
	}
	input.Commands = nil
	for range 6 {
		frame = residencyStep(t, e, input)
	}
	if len(frame.Events) != seats+1 || !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Kind == ArenaDefeatedEvent && event.Target == ArenaNPC
	}) {
		t.Fatalf("synchronized impact lost an event or the authoritative defeat: %d events", len(frame.Events))
	}
}

func TestExpeditionEightPlayersAndVisibilityOverUDP(t *testing.T) {
	lib := expeditionLibrary(t)
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true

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
	defer server.Close()
	if err := sockets.SetTestConditions(35, 15, 500); err != nil {
		t.Fatal(err)
	}
	defer sockets.SetTestConditions(0, 0, 0)
	// Supply the real expedition factory with a large authored layout. Only
	// one portal is near either spawn. The rest must never enter either baseline.
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := layouts[0]
	prototype := layout.Portals[0]
	for i := 1; i < 5000; i++ {
		door := prototype
		door.Key = fmt.Sprintf("arch-%04d", i)
		door.Name = strings.Repeat("门", 30)
		door.Position = exploration.Point{X: -32_000 + int32(i%150)*45, Z: 17_000 + int32(i/150)*75}
		if i == 1 {
			door.Position = exploration.Point{X: 20_000, Z: 0}
		}
		layout.Portals = append(layout.Portals, door)
	}
	initial, err := layout.RoomInitial()
	if err != nil || len(initial) <= 1<<20 {
		t.Fatalf("expected a map larger than 1 MiB, got %d bytes: %v", len(initial), err)
	}
	room, err := server.AddRoom("expedition", netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), Initial: initial, NewWorld: lib.NewExpedition,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	admissions := make([]netcode.Admission, layout.Capacity)
	for i := range admissions {
		admissions[i].Principal = fmt.Sprintf("expedition-%d", i)
	}
	admissions[len(admissions)-1].ActorData = []byte(`{"spawn":{"x":20000,"z":0}}`)
	grants, err := room.ReserveSeats(ctx, admissions, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := room.ReserveSeats(ctx, []netcode.Admission{{Principal: "ninth"}}, time.Second); !errors.Is(err, netcode.ErrRoomFull) {
		t.Fatalf("expedition accepted a ninth reservation: %v", err)
	}

	type visitor struct {
		endpoint *gns.Endpoint
		conn     netcode.Connection
		welcome  *wire.Welcome
		snapshot *wire.Snapshot
	}
	clients := make([]visitor, 0, len(grants))
	for range grants {
		ep, connection, err := sockets.Dial(fmt.Sprintf("127.0.0.1:%d", transport.Port()), true)
		if err != nil {
			t.Fatal(err)
		}
		defer ep.Close()
		clients = append(clients, visitor{endpoint: ep, conn: connection})
	}
	pump := func() {
		t.Helper()
		for i := range clients {
			client := &clients[i]
			if err := client.endpoint.Pump(); err != nil {
				t.Fatal(err)
			}
			for {
				event, found, err := client.endpoint.Read()
				if err != nil {
					t.Fatal(err)
				}
				if !found {
					break
				}
				switch event.Kind {
				case netcode.Connected:
					sendUDP(t, client.endpoint, client.conn, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
						Version: netcode.ProtocolVersion, Room: room.Name(), Ticket: grants[i].Ticket[:],
					}}})
				case netcode.Message:
					var packet wire.Packet
					if err := proto.Unmarshal(event.Data, &packet); err != nil {
						t.Fatal(err)
					}
					if failure := packet.GetFailure(); failure != nil {
						t.Fatalf("UDP client %d failed: %v", i, failure)
					}
					if welcome := packet.GetWelcome(); welcome != nil {
						client.welcome, client.snapshot = welcome, welcome.Baseline
					}
					if update := packet.GetSnapshot(); update != nil && update.GetTick() > client.snapshot.GetTick() {
						client.snapshot = update
					}
				case netcode.Disconnected:
					t.Fatalf("UDP client %d disconnected: reason %d", i, event.Reason)
				}
			}
		}
	}
	wait := func(what string, ready func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			pump()
			if ready() {
				return
			}
			time.Sleep(3 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s: room error %v", what, room.Err())
	}
	wait("all eight UDP welcomes", func() bool {
		return !slices.ContainsFunc(clients, func(client visitor) bool { return client.welcome == nil })
	})
	near, far := &clients[0], &clients[len(clients)-1]
	for _, client := range clients {
		wantKey := prototype.Key
		if client.welcome.ActorId == far.welcome.ActorId {
			wantKey = "arch-0001"
		}
		values := client.welcome.Records
		if len(values) != 1 || values[0].GetKey().GetCollection() != "portals" {
			t.Fatalf("expected one nearby portal for actor %d, got %d records", client.welcome.ActorId, len(values))
		}
		var portal struct{ Key string }
		if err := json.Unmarshal(values[0].Data, &portal); err != nil || portal.Key != wantKey {
			t.Fatalf("expected %s at this spawn, got %q: %v", wantKey, portal.Key, err)
		}
	}
	visible := func(s *wire.Snapshot, id uint32) bool {
		return slices.ContainsFunc(s.GetActors(), func(actor *wire.Actor) bool { return actor.Id == id })
	}
	remoteID, firstID := far.welcome.ActorId, near.welcome.ActorId
	if visible(near.snapshot, remoteID) || visible(far.snapshot, firstID) {
		t.Fatal("distance policy exposed the other side of the map")
	}
	if visible(near.snapshot, uint32(ArenaNPC+4)) || !visible(far.snapshot, uint32(ArenaNPC+4)) {
		t.Fatal("NPC visibility did not depend on the receiving position")
	}
	_, all := room.State()
	if len(all) <= layout.Capacity || len(all) >= layout.Capacity+len(layout.Guards) ||
		slices.ContainsFunc(all, func(actor netcode.ActorState) bool { return actor.ID == ArenaNPC+11 }) {
		t.Fatalf("authority did not limit guard residency to the two watched areas: %+v", all)
	}

	var sequence uint64
	nextInput := time.Now()
	wait("the distant player enters the first player's view", func() bool {
		if time.Now().After(nextInput) {
			sequence++
			nextInput = time.Now().Add(25 * time.Millisecond)
			data, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Move{Move: &wire.Move{
				Epoch: room.Epoch(), Sequence: sequence, X: -1,
			}}})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := far.endpoint.Send(far.conn, data, netcode.Unreliable); err != nil {
				t.Fatal(err)
			}
		}
		return visible(near.snapshot, remoteID)
	})
	t.Logf("weak network profile: 35 ms lag, 15 ms jitter, 5%% loss; tick metrics %+v", room.Metrics())
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

type expeditionHistory map[netcode.ActorID]netcode.ActorState

func (h expeditionHistory) ActorAt(tick netcode.Tick, id netcode.ActorID) (netcode.ActorState, netcode.Tick, bool) {
	actor, found := h[id]
	return actor, tick, found
}

func TestExpeditionRewindUsesAuthoredNeighborhood(t *testing.T) {
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	e := &expedition{layout: &layouts[0], revisions: []uint32{0}}
	command := netcode.Command{Actor: 1, ViewTick: 7, Payload: make([]byte, 8)}
	binary.LittleEndian.PutUint32(command.Payload[4:], uint32(ArenaNPC))
	history := expeditionHistory{1: combat.WithView(netcode.ActorState{ID: 1}, &combat.View{Health: 10})}
	for _, tc := range []struct {
		x, z  int32
		space uint32
		want  bool
	}{
		{15_999, 15_999, 0, true}, {-8_000, -8_000, 0, true},
		{16_000, 0, 0, false}, {0, -8_001, 0, false}, {0, 0, 1, false},
	} {
		history[ArenaNPC] = combat.WithView(netcode.ActorState{ID: ArenaNPC, X: tc.x, Z: tc.z, Space: tc.space}, &combat.View{Health: 10})
		if got := e.aim(history, command, 0, &expeditionCommand{}); got != tc.want {
			t.Fatalf("historical target (%d,%d) space %d: visible %t, want %t", tc.x, tc.z, tc.space, got, tc.want)
		}
	}
}

func TestExpeditionMeleeUsesAuthoritativeHistoricalPosition(t *testing.T) {
	lib := expeditionLibrary(t)
	world, err := lib.NewExpedition(expeditionTestMap(t))
	if err != nil {
		t.Fatal(err)
	}
	defer world.Close()
	const actor netcode.ActorID = 7
	input := netcode.TickInput{Tick: 1, Seats: []netcode.SeatChange{{Actor: actor, Join: true}},
		Players: []netcode.PlayerInput{{Actor: actor}}}
	frame, err := world.Step(input, nil)
	if err != nil {
		t.Fatal(err)
	}
	history := make(expeditionHistory)
	for _, member := range frame.Actors {
		history[member.ID] = member
	}
	player := history[actor]
	payload := binary.LittleEndian.AppendUint32(nil, player.MotionRevision)
	payload = binary.LittleEndian.AppendUint32(payload, uint32(ArenaNPC))
	attack := netcode.Command{Actor: actor, Kind: ArenaMelee, Sequence: 11, Payload: payload, ViewTick: 1}
	input.Seats = nil
	input.ChunkChanges = []netcode.ChunkChange{{Cell: netcode.ChunkID{}, Awake: true}}
	input.Tick++
	input.Commands = []netcode.Command{attack}
	frame, err = world.Step(input, history)
	if err != nil || frame.CommandApplied[0] {
		t.Fatalf("out-of-range history unexpectedly hit: %v %v", frame.CommandApplied, err)
	}
	input.ChunkChanges = nil
	player.X = history[ArenaNPC].X - 350
	history[actor] = player
	input.Tick++
	attack.Sequence = 29
	duplicate := attack
	duplicate.Sequence = 30
	input.Commands = []netcode.Command{attack, duplicate}
	frame, err = world.Step(input, history)
	if err != nil || !slices.Equal(frame.CommandApplied, []bool{true, false}) {
		t.Fatalf("valid historical aim did not start the attack: %v %v", frame.CommandApplied, err)
	}
	origin := attack.PredictionOrigin(0)
	if !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Source == actor && event.Target == ArenaNPC && event.Kind == ArenaWindupEvent &&
			event.Origin != nil && *event.Origin == *origin
	}) {
		t.Fatalf("expedition windup does not identify the accepted command: %+v", frame.Events)
	}
	windup, err := world.(*expedition).SaveReplayState()
	if err != nil {
		t.Fatal(err)
	}
	if err := world.(*expedition).RestoreReplayState(windup); err != nil {
		t.Fatal(err)
	}
	input.Commands = nil
	for range 6 {
		input.Tick++
		frame, err = world.Step(input, history)
		if err != nil {
			t.Fatal(err)
		}
	}
	if !slices.ContainsFunc(frame.Events, func(event netcode.WorldEvent) bool {
		return event.Source == actor && event.Target == ArenaNPC && event.Kind == ArenaHitEvent && event.Value == 10 &&
			event.Origin != nil && *event.Origin == *attack.PredictionOrigin(1)
	}) {
		t.Fatalf("the accepted historical attack did not apply damage on its impact tick: %+v", frame.Events)
	}
}
