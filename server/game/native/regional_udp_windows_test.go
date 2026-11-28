//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

// Each cell contains more than one wire packet of door data. Cells 31 and 32
// meet at x=0, so an ordinary move exercises negative coordinates and eviction.
const (
	doorCells        = 64
	doorsPerCell     = 80
	doorCellSize     = 1024
	openDoorAction   = 7
	chimeDoorAction  = 9
	doorOpenedNotice = 8
	doorPulseNotice  = 9
	doorChimeNotice  = 10
)

type doorGridWorld struct {
	players map[netcode.ActorID]int32
	opened  [doorCells][doorsPerCell]netcode.Tick
	visits  map[netcode.ActorID][]doorVisit
}

type doorVisit struct {
	tick netcode.Tick
	cell int
}

func (*doorGridWorld) TickRate() uint32 { return 60 }
func (*doorGridWorld) Close() error     { return nil }
func (*doorGridWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: doorCellSize, Radius: 0}
}

func doorField(cell, door int, field string, value []byte) netcode.RegionChange {
	return netcode.RegionChange{
		X: int32((cell-doorCells/2)*doorCellSize + doorCellSize/2 + door*3), Z: 0,
		Record: netcode.RoomRecord{Collection: "doors", ID: fmt.Sprintf("c%02d-d%02d.%s", cell, door, field), Data: value},
	}
}

func (*doorGridWorld) InitialFrame() (netcode.Frame, error) {
	fields := make([]netcode.RegionChange, 0, doorCells*doorsPerCell*4)
	for cell := range doorCells {
		for door := range doorsPerCell {
			fields = append(fields,
				doorField(cell, door, "open", []byte{0}),
				doorField(cell, door, "style", []byte{byte(door % 4)}),
				doorField(cell, door, "district", []byte{byte(cell)}),
				doorField(cell, door, "description", bytes.Repeat([]byte{byte('a' + door%26)}, 920)),
			)
		}
	}
	return netcode.Frame{RegionChanges: fields}, nil
}

func (w *doorGridWorld) Step(input netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	for _, seat := range input.Seats {
		if !seat.Join {
			delete(w.players, seat.Actor)
			continue
		}
		x := int32(-doorCellSize / 2)
		if string(seat.Initial) == "east" {
			x = doorCellSize / 2
		}
		w.players[seat.Actor] = x
	}
	frame := netcode.Frame{CommandApplied: make([]bool, len(input.Commands))}
	for _, p := range input.Players {
		x := w.players[p.Actor] + 16*p.Move.X
		w.players[p.Actor] = x
		cell := (int(x) + (doorCells/2)*doorCellSize) / doorCellSize
		if seen := w.visits[p.Actor]; len(seen) == 0 || seen[len(seen)-1].cell != cell {
			w.visits[p.Actor] = append(seen, doorVisit{input.Tick, cell})
		}
		frame.Actors = append(frame.Actors, netcode.ActorState{
			ID: p.Actor, X: x, MoveUnitsPerTick: 16,
		})
	}
	for i, cmd := range input.Commands {
		if (cmd.Kind != openDoorAction && cmd.Kind != chimeDoorAction) || len(cmd.Payload) != 2 {
			continue
		}
		cell, door := int(cmd.Payload[0]), int(cmd.Payload[1])
		x := w.players[cmd.Actor]
		if cell >= doorCells || door >= doorsPerCell {
			continue
		}
		start := int32((cell - doorCells/2) * doorCellSize)
		if x < start || x >= start+doorCellSize {
			continue
		}
		change := doorField(cell, door, "open", []byte{1})
		located := &netcode.EventPosition{Space: change.Space, X: change.X, Z: change.Z}
		value := int32(cell<<8 | door)
		if cmd.Kind == chimeDoorAction {
			if w.opened[cell][door] == 0 {
				continue
			}
			// No record changes. The pulse can pass a stalled transfer while the
			// chime still waits for the last authoritative view of the open door.
			frame.Events = append(frame.Events,
				netcode.WorldEvent{Kind: doorPulseNotice, Value: value, Area: located},
				netcode.WorldEvent{Kind: doorChimeNotice, Value: value, Area: located, AfterRecords: true})
		} else {
			if w.opened[cell][door] != 0 {
				continue
			}
			w.opened[cell][door] = input.Tick
			frame.RegionChanges = append(frame.RegionChanges, change)
			frame.Events = append(frame.Events, netcode.WorldEvent{Kind: doorOpenedNotice, Value: value,
				Area: located, AfterRecords: true})
		}
		frame.CommandApplied[i] = true
	}
	return frame, nil
}

// Inspect the application messages accepted by the actual GNS transport as
// well as the SDK's committed view. This also catches irrelevant data sent
// over UDP and subsequently discarded by the receiver.
type doorWire struct {
	*gns.Endpoint
	actors               map[netcode.Connection]uint32
	joinedAt             map[netcode.Connection]uint64
	batches              map[[2]uint64]doorBatch
	views                map[[2]uint64]int
	nextPage             map[netcode.Connection]time.Time
	recordTick           map[netcode.Connection]uint64
	openDoors            map[doorWireKey]bool
	biggest              int
	stalledBaseline      netcode.Connection
	stalledCrossing      netcode.Connection
	stalledCrossings     int
	crossingTick         uint64
	crossingReleaseAt    time.Time
	snapshotWhileStalled bool
	receiptWhileStalled  bool
	pulseWhileStalled    bool
	noDiffChime          bool
	sounds               []doorSound
	wireErr              error
}

type doorWireKey struct {
	connection netcode.Connection
	value      int32
}

type doorSound struct {
	actor uint32
	kind  uint32
	tick  uint64
	value int32
}

type doorBatch struct {
	packets int
	done    bool
}

func (w *doorWire) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (accepted bool, err error) {
	defer func() {
		if err != nil && w.wireErr == nil {
			w.wireErr = err
		}
	}()
	if id == w.stalledBaseline {
		return false, nil
	}
	var packet wire.Packet
	if err := proto.Unmarshal(data, &packet); err != nil {
		return false, err
	}
	now := time.Now()
	crossingHeld := id == w.stalledCrossing && (w.crossingReleaseAt.IsZero() || now.Before(w.crossingReleaseAt))
	patch := packet.GetRecords()
	if patch != nil && (crossingHeld || now.Before(w.nextPage[id])) {
		return false, nil // Delay only the record pages and retain ordinary reliable messages.
	}
	ok, err := w.Endpoint.Send(id, data, delivery)
	if !ok || err != nil {
		return ok, err
	}
	if snapshot := packet.GetSnapshot(); snapshot != nil && snapshot.Tick > w.crossingTick && crossingHeld {
		w.snapshotWhileStalled = true
	}
	if result := packet.GetResult(); result != nil && result.Tick > w.crossingTick && crossingHeld {
		w.receiptWhileStalled = true
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		w.actors[id] = welcome.ActorId
		w.joinedAt[id] = welcome.Baseline.Tick
		if !welcome.RecordBaselinePending {
			w.recordTick[id] = welcome.Baseline.Tick
		}
		for _, record := range welcome.Records {
			if err := w.visible(id, welcome.Baseline.Tick, record.Key, true); err != nil {
				return false, err
			}
			w.trackDoor(id, record.Key, record.Data)
		}
	}
	if events := packet.GetEvents(); events != nil {
		if delivery != netcode.Reliable || events.Tick <= w.joinedAt[id] {
			return false, fmt.Errorf("door sound from tick %d arrived on a connection joined at %d", events.Tick, w.joinedAt[id])
		}
		for _, item := range events.Items {
			if item.Source != 0 || item.Target != 0 || item.Value < 0 ||
				item.Value>>8 >= doorCells || item.Value&255 >= doorsPerCell {
				return false, fmt.Errorf("unexpected door sound %v", item)
			}
			switch item.Kind {
			case doorPulseNotice:
				if events.AfterRecordsTick != nil || item.Index != 0 {
					return false, fmt.Errorf("independent pulse was fenced or reordered: %v", events)
				}
				if crossingHeld && w.crossingReleaseAt.IsZero() {
					w.pulseWhileStalled = true
					w.crossingReleaseAt = now.Add(120 * time.Millisecond)
				}
			case doorOpenedNotice, doorChimeNotice:
				wantIndex := uint32(0)
				if item.Kind == doorChimeNotice {
					wantIndex = 1
				}
				if item.Index != wantIndex || events.AfterRecordsTick == nil ||
					*events.AfterRecordsTick != w.recordTick[id] || !w.openDoors[doorWireKey{id, item.Value}] {
					return false, fmt.Errorf("door event %v preceded its complete local open record at %d", events, w.recordTick[id])
				}
				if item.Kind == doorChimeNotice && w.actors[id] == 2 {
					w.noDiffChime = *events.AfterRecordsTick < events.Tick
				}
			default:
				return false, fmt.Errorf("unexpected door notice %v", item)
			}
			w.sounds = append(w.sounds, doorSound{w.actors[id], item.Kind, events.Tick, item.Value})
		}
	}
	if patch != nil {
		if len(data) > 24<<10 || len(patch.Upserts)+len(patch.Removed) > 128 {
			return false, fmt.Errorf("oversized record page at tick %d: %d bytes, %d operations", patch.Tick, len(data), len(patch.Upserts)+len(patch.Removed))
		}
		for _, record := range patch.Upserts {
			if err := w.visible(id, patch.Tick, record.Key, true); err != nil {
				return false, err
			}
			w.trackDoor(id, record.Key, record.Data)
		}
		for _, key := range patch.Removed {
			if err := w.visible(id, patch.Tick, key, false); err != nil {
				return false, err
			}
			w.trackDoor(id, key, nil)
		}
		batch := [2]uint64{uint64(id), patch.Tick}
		w.batches[batch] = doorBatch{packets: w.batches[batch].packets + 1, done: !patch.MoreParts}
		w.biggest = max(w.biggest, len(data))
		if patch.MoreParts {
			w.nextPage[id] = now.Add(60 * time.Millisecond)
			// Stall the first connection after its first page, until the SDK times out and resumes.
			if len(w.actors) == 1 && w.stalledBaseline == 0 {
				w.stalledBaseline = id
			}
			// Hold the traveller's remaining pages until its later control pulse passes.
			if w.stalledCrossing != id && w.actors[id] == 1 && len(patch.Removed) > 0 && strings.HasPrefix(patch.Removed[0].Id, "c31-") {
				w.stalledCrossing = id
				w.crossingTick = patch.Tick
				w.crossingReleaseAt = time.Time{}
				w.stalledCrossings++
			}
		} else {
			w.recordTick[id] = patch.Tick
		}
	}
	return ok, err
}

func (w *doorWire) trackDoor(id netcode.Connection, key *wire.RecordKey, value []byte) {
	if !strings.HasSuffix(key.Id, ".open") {
		return
	}
	var cell, door int32
	if count, _ := fmt.Sscanf(key.Id, "c%02d-d%02d.open", &cell, &door); count != 2 {
		return
	}
	if bytes.Equal(value, []byte{1}) {
		w.openDoors[doorWireKey{id, cell<<8 | door}] = true
	} else {
		delete(w.openDoors, doorWireKey{id, cell<<8 | door})
	}
}

func (w *doorWire) visible(id netcode.Connection, tick uint64, key *wire.RecordKey, upsert bool) error {
	actor := w.actors[id]
	cell := 32
	if strings.HasPrefix(key.GetId(), "c31-") {
		cell = 31
	} else if !strings.HasPrefix(key.GetId(), "c32-") {
		return fmt.Errorf("unvisited UDP region in %v", key)
	}
	if key.GetCollection() != "doors" || actor == 0 || actor == 2 && cell != 32 {
		return fmt.Errorf("actor %d received an out-of-scope UDP key %v", actor, key)
	}
	if upsert {
		batch := [2]uint64{uint64(actor), tick}
		if previous, ok := w.views[batch]; ok && previous != cell {
			return fmt.Errorf("actor %d received two regions at tick %d", actor, tick)
		}
		w.views[batch] = cell
	}
	return nil
}

func TestManagedRegionalDoorsUDP(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test regional records with the UDP client")
	}
	sockets := testSockets(t)
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if string(ticket) != "east" && string(ticket) != "west" {
			return netcode.Admission{}, errors.New("unknown grid player")
		}
		return netcode.Admission{Principal: string(ticket), ActorData: ticket}, nil
	})
	endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &doorWire{Endpoint: endpoint, actors: make(map[netcode.Connection]uint32), batches: make(map[[2]uint64]doorBatch),
		views: make(map[[2]uint64]int), nextPage: make(map[netcode.Connection]time.Time), joinedAt: make(map[netcode.Connection]uint64),
		recordTick: make(map[netcode.Connection]uint64), openDoors: make(map[doorWireKey]bool)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	world := &doorGridWorld{players: make(map[netcode.ActorID]int32), visits: make(map[netcode.ActorID][]doorVisit)}
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.PeerInboxSize = 4
	roomConfig.ReliableQueueSize = 6 // minimum for this peer inbox
	room, err := server.AddRoom("door-map", netcode.RoomOptions{
		Config: roomConfig, NewWorld: func([]byte) (netcode.World, error) {
			return world, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, "regional-doors", fmt.Sprintf("127.0.0.1:%d", endpoint.Port())).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.wireErr != nil {
		t.Fatalf("regional records over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.wireErr)
	}
	if !transport.snapshotWhileStalled || !transport.receiptWhileStalled || !transport.pulseWhileStalled || !transport.noDiffChime {
		t.Fatalf("stalled page and no-diff acceptance: snapshot=%t receipt=%t immediate=%t no diff=%t",
			transport.snapshotWhileStalled, transport.receiptWhileStalled, transport.pulseWhileStalled, transport.noDiffChime)
	}
	if transport.stalledCrossings != 2 {
		t.Fatalf("expected both east crossings to be held, held %d", transport.stalledCrossings)
	}
	heard := make(map[doorSound]bool)
	for _, sound := range transport.sounds {
		cell, door := int(sound.value>>8), int(sound.value&255)
		if sound.actor == 1 && sound.kind == doorOpenedNotice && cell == doorCells/2 && door == 4 {
			t.Fatal("the event packet reached GNS after its observer left the audience")
		}
		if heard[sound] || (sound.kind == doorOpenedNotice && uint64(world.opened[cell][door]) != sound.tick) {
			t.Fatalf("door %d/%d sound replayed at tick %d; it opened at %d", cell, door, sound.tick, world.opened[cell][door])
		}
		heard[sound] = true
		batch := [2]uint64{uint64(sound.actor), sound.tick}
		if prior, ok := transport.views[batch]; ok && prior != cell {
			t.Fatalf("actor %d received records and sound from different cells at tick %d", sound.actor, sound.tick)
		}
		transport.views[batch] = cell
	}
	for batch, cell := range transport.views {
		expected := -1
		for _, visit := range world.visits[netcode.ActorID(batch[0])] {
			if uint64(visit.tick) > batch[1] {
				break
			}
			expected = visit.cell
		}
		if cell != expected {
			t.Fatalf("wire placed actor %d in cell %d at tick %d; authoritative cell was %d", batch[0], cell, batch[1], expected)
		}
	}
	var paged, interrupted, largestBatch int
	for _, batch := range transport.batches {
		if !batch.done {
			interrupted++
		} else if batch.packets > 1 {
			paged++
			largestBatch = max(largestBatch, batch.packets)
		}
	}
	if paged != 7 || interrupted != 1 {
		t.Fatalf("expected seven complete multipage batches and one interrupted baseline; paged=%d interrupted=%d", paged, interrupted)
	}
	t.Logf("%d doors in %d cells, one interrupted baseline and %d complete multipage batches; largest batch %d packets, largest record packet %d bytes",
		doorCells*doorsPerCell, doorCells, paged, largestBatch, transport.biggest)
}
