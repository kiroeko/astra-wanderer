//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

const markersPerCell = 32

type districtWorld struct {
	grid   netcode.RecordGrid
	actors map[netcode.ActorID]netcode.ActorState
}

func (w *districtWorld) RecordGrid() netcode.RecordGrid { return w.grid }
func (*districtWorld) TickRate() uint32                 { return 60 }
func (*districtWorld) Close() error                     { return nil }

func districtKey(floor, x, z, field int) int { return ((floor*16+x+6)*16+z+6)*markersPerCell + field }

func (w *districtWorld) marker(floor, x, z, field int, tick netcode.Tick) netcode.RegionChange {
	return netcode.RegionChange{
		Record: netcode.RoomRecord{Collection: "district", ID: strconv.Itoa(districtKey(floor, x, z, field)), Data: binary.LittleEndian.AppendUint64(nil, uint64(tick))},
		Space:  uint32(floor), X: int32(x)*w.grid.CellSize + 1, Z: int32(z)*w.grid.CellSize + 1,
	}
}

func (w *districtWorld) InitialFrame() (netcode.Frame, error) {
	var frame netcode.Frame
	for floor := range 2 {
		for x := -3; x <= 6; x++ {
			for z := -3; z <= 3; z++ {
				for field := range markersPerCell {
					frame.RegionChanges = append(frame.RegionChanges, w.marker(floor, x, z, field, 0))
				}
			}
		}
	}
	return frame, nil
}

func (w *districtWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, seat := range input.Seats {
		if !seat.Join {
			delete(w.actors, seat.Actor)
			continue
		}
		a := netcode.ActorState{ID: seat.Actor, X: -96, Z: -96, MoveUnitsPerTick: 24}
		if seat.Initial[0] >= 60 {
			a.Space = 1
		} else if seat.Initial[0] >= 58 {
			a.X, a.Z = 4*w.grid.CellSize+96, w.grid.CellSize+96
		} else if seat.Initial[0] == 57 {
			a.Z = w.grid.CellSize + 96
		} else if seat.Initial[0] == 56 {
			a.X = w.grid.CellSize + 96
		}
		w.actors[seat.Actor] = a
	}
	for _, p := range input.Players {
		a := w.actors[p.Actor]
		a.X += a.MoveUnitsPerTick * p.Move.X
		a.Z += a.MoveUnitsPerTick * p.Move.Z
		w.actors[p.Actor] = a
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for i, cmd := range input.Commands {
		a := w.actors[cmd.Actor]
		switch cmd.Kind {
		case 1:
			// Include the strip watched by the two stationary boundary witnesses.
			// Emit each changed cell once, also on both sides of space boundaries.
			for floor := range 2 {
				for x := -2; x <= 5; x++ {
					for z := -2; z <= 2; z++ {
						home := x <= 0 && z <= 0
						remote := x >= 3 && z >= 0
						edge := floor == 0 && (x >= 0 && x <= 2 && z <= 0 || x <= 0 && z >= 0)
						if home || remote || edge {
							m := w.marker(floor, x, z, 0, input.Tick)
							frame.RegionChanges = append(frame.RegionChanges, m)
							frame.Events = append(frame.Events, netcode.WorldEvent{Kind: 1, Value: int32(districtKey(floor, x, z, 0)),
								Area: &netcode.EventPosition{Space: m.Space, X: m.X, Z: m.Z}})
						}
					}
				}
			}
		case 2: // Travel to the distant district.
			a.X, a.Z = 4*w.grid.CellSize+96, w.grid.CellSize+96
		case 3:
			a.Space = 1
		case 4:
			a.Space, a.X, a.Z = 0, -96, -96
		default:
			continue
		}
		if cmd.Kind != 1 {
			a.MotionRevision++
			w.actors[cmd.Actor] = a
		}
		frame.CommandApplied[i] = true
	}
	for _, p := range input.Players {
		frame.Actors = append(frame.Actors, w.actors[p.Actor])
	}
	return frame, nil
}

type districtDiff struct{ added, removed, changed int }
type districtSubscriber struct {
	values    map[string][]byte
	batch     districtDiff
	commits   []districtDiff
	soundTick uint64
	soundKeys map[string]bool
	pulses    int
}
type districtWire struct {
	*gns.Endpoint
	seats      map[netcode.Connection]*districtSubscriber
	room       *netcode.Room
	nextSample time.Time
	hotspot    *netcode.RegionMetrics
}

func (w *districtWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	if w.hotspot == nil && time.Now().After(w.nextSample) {
		w.nextSample = time.Now().Add(100 * time.Millisecond)
		s := w.room.Metrics().Region
		if s != nil && s.ConnectedSeats == 64 && len(s.HotCells) > 0 && s.HotCells[0].Players == 56 {
			w.hotspot = s
		}
	}
	ok, err := w.Endpoint.Send(id, data, delivery)
	if !ok || err != nil || delivery != netcode.Reliable {
		return ok, err
	}
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		if !welcome.RecordBaselinePending || len(welcome.Records) != 0 {
			return false, fmt.Errorf("expected deferred 288-key baseline")
		}
		w.seats[id] = &districtSubscriber{values: make(map[string][]byte)}
	}
	if events := packet.GetEvents(); events != nil {
		s := w.seats[id]
		if s == nil || len(events.Items) != 9 || events.Tick <= s.soundTick || len(s.soundKeys) != 0 {
			return false, fmt.Errorf("unexpected, repeated or unfinished district sound batch at tick %d", events.Tick)
		}
		s.pulses++
		s.soundTick, s.soundKeys = events.Tick, make(map[string]bool, 9)
		for _, sound := range events.Items {
			key := strconv.Itoa(int(sound.Value))
			if sound.Kind != 1 || sound.Source != 0 || sound.Target != 0 || s.soundKeys[key] {
				return false, fmt.Errorf("unknown or duplicate localized sound %v", sound)
			}
			s.soundKeys[key] = true
		}
	}
	if patch := packet.GetRecords(); patch != nil {
		s := w.seats[id]
		if s == nil {
			return false, fmt.Errorf("room records arrived before welcome")
		}
		for _, key := range patch.Removed {
			if _, exists := s.values[key.Id]; !exists {
				return false, fmt.Errorf("double removal of %s", key.Id)
			}
			delete(s.values, key.Id)
			s.batch.removed++
		}
		for _, item := range patch.Upserts {
			value, exists := s.values[item.Key.Id]
			if exists {
				if bytes.Equal(value, item.Data) {
					return false, fmt.Errorf("unchanged shared key %s resent at tick %d", item.Key.Id, patch.Tick)
				}
				if s.soundTick != patch.Tick || !s.soundKeys[item.Key.Id] ||
					len(item.Data) != 8 || binary.LittleEndian.Uint64(item.Data) != patch.Tick {
					return false, fmt.Errorf("changed %s did not match its sound and source tick %d", item.Key.Id, patch.Tick)
				}
				delete(s.soundKeys, item.Key.Id)
				s.batch.changed++
			} else {
				s.batch.added++
			}
			s.values[item.Key.Id] = item.Data
		}
		if !patch.MoreParts {
			s.commits = append(s.commits, s.batch)
			s.batch = districtDiff{}
		}
	}
	return ok, err
}

func TestManagedNineCellNeighborhoodUDP(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 for the 64-client UDP neighborhood acceptance")
	}
	sockets := testSockets(t)
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	grid := *layouts[0].RecordGrid
	grid.SpatialActors = true
	if grid.Radius != 1 {
		t.Fatalf("expected the exploration nine-cell grid, got %+v", grid)
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if len(ticket) != 1 || ticket[0] >= 64 {
			return netcode.Admission{}, fmt.Errorf("unknown test subscriber")
		}
		return netcode.Admission{Principal: strconv.Itoa(int(ticket[0])), ActorData: ticket}, nil
	})
	endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	trace := &districtWire{Endpoint: endpoint, seats: make(map[netcode.Connection]*districtSubscriber)}
	server, err := netcode.NewServer(trace, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 64
	room, err := server.AddRoom("districts", netcode.RoomOptions{Config: roomConfig, NewWorld: func([]byte) (netcode.World, error) {
		return &districtWorld{grid: grid, actors: make(map[netcode.ActorID]netcode.ActorState)}, nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	trace.room = room
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, "nine-cells", fmt.Sprintf("127.0.0.1:%d", endpoint.Port())).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil {
		t.Fatalf("client=%v server=%v room=%v", clientErr, serverErr, room.Err())
	}
	if trace.hotspot == nil {
		t.Fatal("the live room never reported a 56-player hotspot")
	}
	hot := trace.hotspot.HotCells[0]
	if hot.Space != 0 || hot.X != -1 || hot.Z != -1 || hot.Subscribers != 56 || hot.Records != markersPerCell ||
		trace.hotspot.ResidentRecords != 4480 {
		t.Fatalf("live hotspot disagrees with the fixture: %+v", trace.hotspot)
	}
	totals := map[districtDiff]int{}
	for _, s := range trace.seats {
		if s.pulses != 10 || len(s.soundKeys) != 0 {
			t.Fatalf("expected ten fully matched state and sound batches, got %d with %d unmatched sounds", s.pulses, len(s.soundKeys))
		}
		for _, commit := range s.commits {
			totals[commit]++
		}
	}
	if len(trace.seats) != 64 || len(totals) != 4 || totals[districtDiff{added: 288}] != 64 ||
		totals[districtDiff{changed: 9}] != 64*10 || totals[districtDiff{added: 96, removed: 96}] != 8 ||
		totals[districtDiff{added: 288, removed: 288}] != 3 {
		t.Fatalf("unexpected wire transactions from %d seats: %+v", len(trace.seats), totals)
	}
	t.Logf("wire: 64 nine-cell baselines, 640 nine-cell patches, 8 edge crossings with 192 untouched keys, 3 complete area replacements; hotspot: %d players / %d subscribers at tick %d",
		hot.Players, hot.Subscribers, trace.hotspot.Tick)
}
