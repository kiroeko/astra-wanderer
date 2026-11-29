//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
)

func TestNativeArenaCheckpointResumesBothSeatsOnNewGNSEndpoint(t *testing.T) {
	lib, sockets := expeditionLibrary(t), testSockets(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	serverConfig := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket), ActorData: []byte(`{"spawn":{"x":2500,"z":0}}`)}, nil
	})
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 2
	const roomID = "recoverable-arena"
	initial, err := ArenaInitial([]string{"attack_damage", "max_health"})
	if err != nil {
		t.Fatal(err)
	}
	options := netcode.RoomOptions{Config: roomConfig, Ruleset: ArenaRuleset,
		Initial: initial, StateGraphs: []*netcode.StateGraph{CombatAttributesSchema()}, NewWorld: lib.NewArena, Recovery: &netcode.RoomRecovery{}}

	start := func(opts netcode.RoomOptions) (*netcode.Room, string, func()) {
		t.Helper()
		transport, err := sockets.Listen("127.0.0.1:0", serverConfig.MaxConnections, true)
		if err != nil {
			t.Fatal(err)
		}
		server, err := netcode.NewServer(transport, serverConfig)
		if err != nil {
			transport.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { server.Close() })
		room, err := server.AddRoom(roomID, opts)
		if err != nil {
			t.Fatal(err)
		}
		runCtx, cancel := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- server.Run(runCtx) }()
		return room, fmt.Sprintf("127.0.0.1:%d", transport.Port()), func() {
			cancel()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
	}
	join := func(address, ticket string, token []byte) (*gns.Endpoint, netcode.Connection, *wire.Welcome) {
		t.Helper()
		client, connection, err := sockets.Dial(address, true)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close() })
		reply := waitForUDP(t, ctx, client, func(event netcode.TransportEvent) bool {
			if event.Kind == netcode.Connected {
				sendUDP(t, client, connection, &wire.Packet{Body: &wire.Packet_Join{Join: &wire.Join{
					Version: netcode.ProtocolVersion, Room: roomID, Ticket: []byte(ticket), ResumeToken: token,
				}}})
			}
			return event.Kind == netcode.Message
		}, func(packet *wire.Packet) bool { return packet.GetWelcome() != nil || packet.GetFailure() != nil })
		if reply.GetWelcome() == nil {
			t.Fatalf("native authority rejected join: %v", reply)
		}
		return client, connection, reply.GetWelcome()
	}

	original, address, closeOriginal := start(options)
	client, connection, first := join(address, "first", nil)
	_, _, second := join(address, "second", nil)
	assertArenaAttributeView(t, first, "p0", 10)
	assertArenaAttributeView(t, second, "p1", 10)
	epoch := original.Epoch()
	attack := &wire.Packet{Body: &wire.Packet_Action{Action: &wire.Action{Epoch: epoch, Sequence: 1,
		Kind: ArenaAttackBuff, IssuedTick: second.Baseline.Tick}}}
	sendUDP(t, client, connection, attack)
	result := waitForUDP(t, ctx, client, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult() != nil }).GetResult()
	if result.Code != wire.ResultCode_RESULT_CODE_APPLIED {
		t.Fatalf("expected attack buff before handoff: %v", result)
	}
	checkpoint, err := original.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	closeOriginal()
	options.Recovery = &netcode.RoomRecovery{Checkpoint: checkpoint}
	recovered, newAddress, closeRecovered := start(options)
	defer closeRecovered()
	if address == newAddress || recovered.Epoch() != epoch {
		t.Fatal("fixture needs a separate endpoint and the same logical room epoch")
	}
	client, connection, resumed := join(newAddress, "", first.ResumeToken)
	_, _, resumedSecond := join(newAddress, "", second.ResumeToken)
	assertArenaAttributeView(t, resumed, "p0", 15)
	assertArenaAttributeView(t, resumedSecond, "p1", 10)
	if resumed.ActorId != first.ActorId || resumedSecond.ActorId != second.ActorId || len(resumed.Baseline.Actors) != 3 ||
		resumed.Baseline.Tick <= result.Tick || resumed.LastActionSequence != 1 {
		t.Fatalf("invalid restored authority baselines: %v / %v", resumed, resumedSecond)
	}
	var expires uint64
	for _, actor := range resumed.Baseline.Actors {
		if actor.Id == resumed.ActorId && len(actor.Statuses) == 1 && actor.Statuses[0].Id == ArenaAttackBuffStatus {
			expires = actor.Statuses[0].ExpiresAtTick
		}
	}
	if expires != result.Tick+3*uint64(roomConfig.TicksPerSecond) {
		t.Fatalf("buff timer was changed by authority restore: expires=%d, action=%v", expires, result)
	}
	sendUDP(t, client, connection, attack)
	replayed := waitForUDP(t, ctx, client, func(event netcode.TransportEvent) bool { return event.Kind == netcode.Message },
		func(packet *wire.Packet) bool { return packet.GetResult() != nil }).GetResult()
	if replayed.Tick != result.Tick || replayed.Code != result.Code {
		t.Fatalf("duplicate action was reapplied instead of returning its prior receipt: %v / %v", result, replayed)
	}
}

func assertArenaAttributeView(t *testing.T, welcome *wire.Welcome, root string, damage int) {
	t.Helper()
	got := make(map[string]string)
	for _, record := range welcome.Records {
		if record.Key.Collection != CombatAttributesCollection {
			continue
		}
		if !strings.HasPrefix(record.Key.Id, root+"."+root) {
			t.Fatalf("received another seat's attributes: %v", record)
		}
		got[record.Key.Id] = string(record.Data)
	}
	if len(got) != 3 || got[root+"."+root+".stats.attack_damage"] != fmt.Sprintf(`["int64",%d]`, damage) ||
		got[root+"."+root+".stats.max_health"] != `["int64",200]` {
		t.Fatalf("unexpected effective attribute baseline: %v", got)
	}
}
