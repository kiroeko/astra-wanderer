//go:build windows && amd64

package backend

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestPostgresRealtimeDisconnectNativeGNS(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL to exercise the actual GNS bridge")
	}
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	lib, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	socket, err := lib.Listen("127.0.0.1:0", 8, true)
	if err != nil {
		t.Fatal(err)
	}
	opts := netcode.DefaultServerConfig(nil)
	opts.RequireReservations = true
	network, err := netcode.NewServer(socket, opts)
	if err != nil {
		_ = socket.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	udp := fmt.Sprintf("127.0.0.1:%d", socket.Port())
	go func() { _ = network.Run(ctx) }()

	events := make(chan PlatformEvent, 32)
	handler, err := NewPlatformEvents(ctx, PlatformEventOptions{Handlers: []PlatformEventHandler{
		func(_ context.Context, event PlatformEvent) error { events <- event; return nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { stop(); handler.Wait() }()
	mode := useMatchPolicy("disconnect-gns-"+rand.Text(), MatchPolicy{})
	mode.Options.Config.MaxPlayers = 5
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	cluster := rand.Text() + rand.Text()
	entry, entryHTTP := disconnectTestHost(t, ctx, first, cluster, mode, nil, "", APIOptions{}, nil)
	worker, _ := disconnectTestHost(t, ctx, second, cluster, mode, network, udp, APIOptions{Events: handler}, nil)
	target, sibling := presenceTestSessions(t, ctx, first)
	room, err := worker.rooms.Create(ctx, target.ID, CreateRoom{Name: "Targeted disconnect", Mode: mode.Key}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	createCharacter := func(name string) Character {
		t.Helper()
		character, err := first.CreateCharacter(ctx, target.ID, name, "fixture", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	reserve := func(user Session, character Character) JoinGrant {
		t.Helper()
		var grant JoinGrant
		roomTestRequest(t, ctx, entryHTTP, http.MethodPost, "/v1/rooms/"+room.ID+"/reservations", user.AccessToken,
			fmt.Sprintf(`{"character_id":"%s"}`, character.ID), http.StatusCreated, &grant)
		return grant
	}
	dial := func(grant JoinGrant) *disconnectGNSClient {
		t.Helper()
		ticket, err := base64.RawURLEncoding.DecodeString(grant.Ticket)
		if err != nil {
			t.Fatal(err)
		}
		return dialDisconnectGNS(t, ctx, lib, udp, room.ID, ticket, nil)
	}

	closingCharacter := createCharacter("Disconnect target")
	original := reserve(target, closingCharacter)
	roomTestRequest(t, ctx, entryHTTP, http.MethodPost, "/v1/rooms/"+room.ID+"/reservations", sibling.AccessToken,
		fmt.Sprintf(`{"character_id":"%s"}`, closingCharacter.ID), http.StatusForbidden, nil)
	if again := reserve(target, closingCharacter); again.Ticket != original.Ticket || !again.ExpiresAt.Equal(original.ExpiresAt) {
		t.Fatal("the bound login could not recover its original pending ticket")
	}
	closing := dial(original)
	replacing := dial(reserve(target, createCharacter("Taking over")))
	other := dial(reserve(sibling, createCharacter("Same account other login")))
	brokered, err := worker.rooms.Reserve(ctx, room.ID, []Character{createCharacter("Unbound brokered grant")})
	if err != nil {
		t.Fatal(err)
	}
	unbound := dial(brokered[0])
	pending := reserve(target, createCharacter("Unused reservation"))
	got, err := entry.DisconnectRealtimeSession(ctx, target.ID, target.SessionID, DisconnectSessionRequested)
	if err != nil || got != (RealtimeDisconnectResult{GNS: 2}) {
		t.Fatalf("captured reservation, other login, or unscoped seat: %+v %v", got, err)
	}
	// Freeze live dispatch until a transport takeover and a new reservation
	// redemption occur. Neither link appears in the captured command.
	after := dialDisconnectGNS(t, ctx, lib, udp, room.ID, nil, replacing.welcome.ResumeToken)
	if after.welcome.ActorId != replacing.welcome.ActorId {
		t.Fatal("transport takeover changed the actor")
	}
	redeemed := dial(pending)
	go worker.RunLive(ctx)
	var reason int32
	analyticsEventually(t, ctx, func() bool {
		for {
			event, ok, err := closing.endpoint.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				return false
			}
			if event.Kind == netcode.Disconnected {
				reason = event.Reason
				return true
			}
		}
	})
	if reason != 1000 {
		t.Fatalf("wanted intentional GNS application close, got %d", reason)
	}
	for {
		event := waitRealtimeLifecycle(t, ctx, events)
		if event.Realtime.Stage != RealtimeLinkDisconnected {
			continue
		}
		if e := event.Realtime; e.Transport != RealtimeRoomGNS || e.Room != room.ID || e.Principal != closingCharacter.ID ||
			e.Actor != netcode.ActorID(closing.welcome.ActorId) || e.LinkVersion != 1 ||
			e.EndReason != RealtimeEndReason(DisconnectSessionRequested) {
			t.Fatalf("an incorrect physical GNS connection ended: %+v", e)
		}
		break
	}
	resumed := dialDisconnectGNS(t, ctx, lib, udp, room.ID, nil, closing.welcome.ResumeToken)
	if resumed.welcome.ActorId != closing.welcome.ActorId || resumed.welcome.Baseline.Epoch != closing.welcome.Baseline.Epoch {
		t.Fatal("targeted transport close invalidated the existing seat's resume credential")
	}
	for _, protected := range []*disconnectGNSClient{other, unbound, after, redeemed} {
		protected.awaitTick(t, ctx, resumed.welcome.Baseline.Tick)
	}
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, "/v1/characters", target.AccessToken, "", http.StatusOK, nil)
	rotated, err := first.Refresh(ctx, target.RefreshToken)
	if err != nil || rotated.SessionID != target.SessionID {
		t.Fatalf("targeted disconnect invalidated the login refresh credential: %v", err)
	}
	roomTestRequest(t, ctx, entryHTTP, http.MethodGet, "/v1/characters", rotated.AccessToken, "", http.StatusOK, nil)
}

type disconnectGNSClient struct {
	endpoint *gns.Endpoint
	welcome  *wire.Welcome
}

func dialDisconnectGNS(t *testing.T, ctx context.Context, lib *gns.Library, udp, room string, ticket, resume []byte) *disconnectGNSClient {
	t.Helper()
	peer, conn, err := lib.Dial(udp, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = peer.Close() })
	packet, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{
		Join: &wire.Join{Version: netcode.ProtocolVersion, Room: room, Ticket: ticket, ResumeToken: resume},
	}})
	if err != nil {
		t.Fatal(err)
	}
	client := &disconnectGNSClient{endpoint: peer}
	analyticsEventually(t, ctx, func() bool {
		for {
			event, available, err := peer.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !available {
				return false
			}
			switch event.Kind {
			case netcode.Connected:
				if accepted, err := peer.Send(conn, packet, netcode.Reliable); !accepted || err != nil {
					t.Fatalf("send real GNS join: %v %v", accepted, err)
				}
			case netcode.Disconnected:
				t.Fatalf("GNS closed before welcome: %d", event.Reason)
			case netcode.Message:
				var incoming wire.Packet
				if err := proto.Unmarshal(event.Data, &incoming); err != nil || incoming.GetFailure() != nil {
					t.Fatalf("GNS rejected fixture join: %s %v", incoming.String(), err)
				}
				if client.welcome = incoming.GetWelcome(); client.welcome != nil {
					return true
				}
			}
		}
	})
	return client
}

func (c *disconnectGNSClient) awaitTick(t *testing.T, ctx context.Context, tick uint64) {
	t.Helper()
	analyticsEventually(t, ctx, func() bool {
		for {
			event, available, err := c.endpoint.Read()
			if err != nil {
				t.Fatal(err)
			}
			if !available {
				return false
			}
			if event.Kind == netcode.Disconnected {
				t.Fatalf("untargeted actor %d lost its physical link: %d", c.welcome.ActorId, event.Reason)
			}
			if event.Kind == netcode.Message {
				var packet wire.Packet
				if err := proto.Unmarshal(event.Data, &packet); err != nil {
					t.Fatal(err)
				}
				if snapshot := packet.GetSnapshot(); snapshot != nil && snapshot.Tick > tick {
					return true
				}
			}
		}
	})
}
