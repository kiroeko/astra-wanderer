//go:build windows && amd64

package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"google.golang.org/protobuf/proto"
)

func TestPostgresRoomMembershipAcrossHostsGNS(t *testing.T) {
	dll := os.Getenv("ASTRA_NATIVE_DLL")
	if dll == "" {
		t.Skip("set ASTRA_NATIVE_DLL to exercise the native UDP bridge")
	}
	lib, err := gns.Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	checkRoomMembershipAcrossHosts(t, func(t *testing.T, ctx context.Context, store *Store, key string, mode Mode, events *PlatformEvents) (*Rooms, *httptest.Server, dialMembershipSeat) {
		socket, err := lib.Listen("127.0.0.1:0", 8, true)
		if err != nil {
			t.Fatal(err)
		}
		cfg := netcode.DefaultServerConfig(nil)
		cfg.RequireReservations = true
		network, err := netcode.NewServer(socket, cfg)
		if err != nil {
			_ = socket.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = network.Close() })
		httpServer := httptest.NewUnstartedServer(nil)
		t.Cleanup(httpServer.Close)
		udp := fmt.Sprintf("127.0.0.1:%d", socket.Port())
		rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://" + httpServer.Listener.Addr().String(), UDP: udp, DirectIP: true}, []Mode{mode})
		if err != nil {
			t.Fatal(err)
		}
		if err := publishTestCluster(ctx, rooms, store, key, HostClusterOptions{}); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = rooms.ReleaseHost(context.Background()) })
		api, err := NewAPI(store, rooms, APIOptions{Events: events, Templates: []CharacterTemplate{
			{Key: "fixture", Name: "Fixture", Initial: json.RawMessage("{}")},
		}})
		if err != nil {
			t.Fatal(err)
		}
		httpServer.Config.Handler = api
		httpServer.Start()
		go func() { _ = network.Run(ctx) }()

		dial := func(name string, ticket, resume []byte) (*wire.Welcome, func()) {
			peer, conn, err := lib.Dial(udp, true)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = peer.Close() })
			packet, err := proto.Marshal(&wire.Packet{Body: &wire.Packet_Join{
				Join: &wire.Join{Version: netcode.ProtocolVersion, Room: name, Ticket: ticket, ResumeToken: resume},
			}})
			if err != nil {
				t.Fatal(err)
			}
			var welcome *wire.Welcome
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
							t.Fatalf("send GNS join: %v %v", accepted, err)
						}
					case netcode.Disconnected:
						t.Fatalf("GNS reconnect closed before Welcome: %d", event.Reason)
					case netcode.Message:
						var incoming wire.Packet
						if err := proto.Unmarshal(event.Data, &incoming); err != nil || incoming.GetFailure() != nil {
							t.Fatalf("GNS roster fixture join: %s %v", incoming.String(), err)
						}
						if welcome = incoming.GetWelcome(); welcome != nil {
							return true
						}
					}
				}
			})
			return welcome, func() { peer.Disconnect(conn, false) }
		}
		return rooms, httpServer, dial
	})
}
