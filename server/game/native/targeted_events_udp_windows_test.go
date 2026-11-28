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

const (
	targetedRoom             = "targeted-events"
	targetedAction           = 31
	targetedRecordCount      = 28 // Forces separate parts at the 24 KiB wire limit.
	targetedRoomRounds       = 3
	targetedRecordCollection = "personal"
)

const (
	onlyNotice uint32 = iota + 1
	exceptNotice
	publicNotice
	personalRecordNotice
	emptyAudienceNotice
	outsideAreaNotice
	includeAndExcludeNotice
)

func targetedPayload(kind uint32, round byte) []byte { return []byte{0, 0x80, 0xff, byte(kind), round} }

type targetedEventWorld struct {
	round   byte
	updated map[netcode.ActorID]byte
}

func (*targetedEventWorld) Close() error     { return nil }
func (*targetedEventWorld) TickRate() uint32 { return 60 }
func (*targetedEventWorld) RecordGrid() netcode.RecordGrid {
	return netcode.RecordGrid{CellSize: 1024, SpatialActors: true}
}

func (*targetedEventWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }

func (w *targetedEventWorld) Step(in netcode.TickInput, _ netcode.History) (netcode.Frame, error) {
	frame := netcode.Frame{CommandApplied: make([]bool, len(in.Commands))}
	for _, p := range in.Players {
		frame.Actors = append(frame.Actors, netcode.ActorState{ID: p.Actor, X: int32(p.Actor) * 100})
	}
	for i, cmd := range in.Commands {
		if cmd.Kind != targetedAction || len(cmd.Payload) != 0 || w.round == targetedRoomRounds || len(in.Players) != 3 {
			continue
		}
		w.round++
		w.updated[cmd.Actor] = w.round
		local := &netcode.EventPosition{X: 100}
		private := &netcode.EventRecipients{Only: []netcode.ActorID{cmd.Actor, cmd.Actor}}
		// The authoritative actor controls single-seat replies. Action payloads
		// cannot supply the recipient set. All observers share the same AOI.
		notices := []netcode.WorldEvent{
			{Kind: onlyNotice, Recipients: private},
			{Kind: exceptNotice, Recipients: &netcode.EventRecipients{Except: []netcode.ActorID{cmd.Actor}}},
			{Kind: publicNotice},
			{Kind: personalRecordNotice, Recipients: private, Area: local, AfterRecords: true},
			{Kind: emptyAudienceNotice, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}},
			{Kind: outsideAreaNotice, Recipients: private, Area: &netcode.EventPosition{X: 2048}},
			{Kind: includeAndExcludeNotice, Recipients: &netcode.EventRecipients{
				Only: []netcode.ActorID{3, cmd.Actor}, Except: []netcode.ActorID{cmd.Actor},
			}},
		}
		for j := range notices {
			notices[j].Source = cmd.Actor
			notices[j].Value = int32(w.round)
			notices[j].Payload = targetedPayload(notices[j].Kind, w.round)
		}
		frame.Events = append(frame.Events, notices...)
		frame.CommandApplied[i] = true
	}
	for actor, round := range w.updated {
		data := bytes.Repeat([]byte{round}, netcode.MaxRecordData)
		for slot := range targetedRecordCount {
			frame.Records = append(frame.Records, netcode.RoomRecord{
				Collection: targetedRecordCollection, ID: fmt.Sprintf("%d-%02d", actor, slot), Owner: actor, Data: data,
			})
		}
	}
	return frame, nil
}

type targetedDelivery struct {
	actor, kind uint32
	round       byte
}

type targetedPeer struct {
	actor                   uint32
	welcomeTick, recordTick uint64
	committed, receiving    byte
	parts                   uint32
	fields                  int
	heldUntil               time.Time
}

// Inspect application envelopes accepted by GNS as well as the SDK view.
// Catch delivery to a wrong peer even if SDK-side filtering could hide it.
type targetedEventWire struct {
	*gns.Endpoint
	peers        map[netcode.Connection]*targetedPeer
	delivered    map[targetedDelivery]bool
	welcomeCount map[uint32]int
	holds        int
	err          error
}

func (w *targetedEventWire) Send(id netcode.Connection, raw []byte, delivery netcode.Delivery) (accepted bool, err error) {
	defer func() {
		if err != nil && w.err == nil {
			w.err = err
		}
	}()
	var packet wire.Packet
	if err := proto.Unmarshal(raw, &packet); err != nil {
		return false, err
	}
	peer := w.peers[id]
	patch := packet.GetRecords()
	if patch != nil && patch.PartIndex > 0 && peer != nil && time.Now().Before(peer.heldUntil) {
		w.holds++
		return false, nil
	}
	ok, err := w.Endpoint.Send(id, raw, delivery)
	if !ok || err != nil {
		return ok, err
	}
	if welcome := packet.GetWelcome(); welcome != nil {
		if len(welcome.Records) != 0 {
			return false, errors.New("a multipage personal projection was sent inline")
		}
		w.welcomeCount[welcome.ActorId]++
		w.peers[id] = &targetedPeer{actor: welcome.ActorId, welcomeTick: welcome.Baseline.Tick}
	}
	if patch != nil {
		if peer == nil {
			return false, errors.New("personal records preceded welcome")
		}
		if err := peer.acceptRecords(patch); err != nil {
			return false, err
		}
	}
	if events := packet.GetEvents(); events != nil {
		if delivery != netcode.Reliable {
			return false, errors.New("a targeted event was sent without reliability")
		}
		if peer == nil || events.Tick <= peer.welcomeTick {
			return false, errors.New("a past event reached a new connection")
		}
		for _, item := range events.Items {
			if item.Value < 1 || item.Value > targetedRoomRounds {
				return false, fmt.Errorf("invalid event round %d", item.Value)
			}
			round := byte(item.Value)
			sender := targetedRoomSender(round)
			entry := targetedDelivery{actor: peer.actor, kind: item.Kind, round: round}
			if item.Source != sender || item.Target != 0 || item.Index != item.Kind-1 ||
				!bytes.Equal(item.Payload, targetedPayload(item.Kind, round)) ||
				!targetedRoomDelivers(entry, sender) || w.delivered[entry] {
				return false, fmt.Errorf("unexpected event %v was accepted by GNS for actor %d", item, peer.actor)
			}
			if item.Kind == personalRecordNotice {
				if events.AfterRecordsTick == nil || events.GetAfterRecordsTick() != peer.recordTick || peer.committed != round {
					return false, fmt.Errorf("private event reached actor %d before personal records for round %d", peer.actor, round)
				}
			} else if events.AfterRecordsTick != nil || (item.Kind == publicNotice && peer.actor == sender && peer.committed == round) {
				return false, fmt.Errorf("immediate event waited for actor %d's personal records", peer.actor)
			}
			w.delivered[entry] = true
		}
	}
	return true, nil
}

func (p *targetedPeer) acceptRecords(patch *wire.RecordPatch) error {
	if patch.PartIndex != p.parts || len(patch.Removed) != 0 || len(patch.Upserts) == 0 {
		return fmt.Errorf("unexpected record part %d for actor %d", patch.PartIndex, p.actor)
	}
	if patch.PartIndex == 0 {
		p.receiving = 0
		p.fields = 0
		p.heldUntil = time.Now().Add(120 * time.Millisecond)
	}
	for _, record := range patch.Upserts {
		if record.Key == nil || record.Key.Collection != targetedRecordCollection ||
			!strings.HasPrefix(record.Key.Id, fmt.Sprintf("%d-", p.actor)) || len(record.Data) != netcode.MaxRecordData {
			return fmt.Errorf("unexpected personal record key %v reached actor %d", record.Key, p.actor)
		}
		if p.fields == 0 {
			p.receiving = record.Data[0]
		}
		if record.Data[0] != p.receiving {
			return fmt.Errorf("actor %d received a mixed personal view", p.actor)
		}
		p.fields++
	}
	p.parts++
	if !patch.MoreParts {
		if p.fields != targetedRecordCount || p.parts < 2 {
			return fmt.Errorf("actor %d received %d fields in %d parts", p.actor, p.fields, p.parts)
		}
		p.parts = 0
		p.recordTick, p.committed = patch.Tick, p.receiving
	}
	return nil
}

func targetedRoomSender(round byte) uint32 {
	if round == 2 {
		return 2
	}
	return 1
}

func targetedRoomDelivers(entry targetedDelivery, sender uint32) bool {
	switch entry.kind {
	case onlyNotice, personalRecordNotice:
		return entry.actor == sender
	case exceptNotice:
		return entry.actor != sender
	case publicNotice:
		return true
	case includeAndExcludeNotice:
		return entry.actor == 3
	default:
		return false
	}
}

func TestManagedTargetedEventsUDP(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if os.Getenv("ASTRA_NATIVE_DLL") == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to verify targeted events with the UDP client")
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		principal := string(ticket)
		switch principal {
		case "sender", "peer", "witness":
			return netcode.Admission{Principal: principal}, nil
		default:
			return netcode.Admission{}, errors.New("unknown targeted-event test seat")
		}
	})
	nativeSockets := testSockets(t)
	endpoint, err := nativeSockets.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &targetedEventWire{Endpoint: endpoint, peers: make(map[netcode.Connection]*targetedPeer),
		delivered: make(map[targetedDelivery]bool), welcomeCount: make(map[uint32]int)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		endpoint.Close()
		t.Fatal(err)
	}
	defer server.Close()
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 3
	room, err := server.AddRoom(targetedRoom, netcode.RoomOptions{
		Config: roomConfig, NewWorld: func([]byte) (netcode.World, error) {
			return &targetedEventWorld{updated: make(map[netcode.ActorID]byte)}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, targetedRoom,
		fmt.Sprintf("127.0.0.1:%d", endpoint.Port())).CombinedOutput()
	cancel()
	serverErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || serverErr != nil || room.Err() != nil || transport.err != nil {
		t.Fatalf("targeted events over UDP: client=%v server=%v room=%v wire=%v", clientErr, serverErr, room.Err(), transport.err)
	}
	for round := byte(1); round <= targetedRoomRounds; round++ {
		for actor := uint32(1); actor <= 3; actor++ {
			for kind := onlyNotice; kind <= includeAndExcludeNotice; kind++ {
				entry := targetedDelivery{actor: actor, kind: kind, round: round}
				if transport.delivered[entry] != targetedRoomDelivers(entry, targetedRoomSender(round)) {
					t.Fatalf("wrong GNS recipient for %+v", entry)
				}
			}
		}
	}
	if transport.welcomeCount[1] != 2 || transport.welcomeCount[2] != 1 || transport.welcomeCount[3] != 1 || transport.holds == 0 {
		t.Fatalf("expected all seats, a same-seat reconnection and blocked record pages, got welcomes=%v holds=%d", transport.welcomeCount, transport.holds)
	}
}
