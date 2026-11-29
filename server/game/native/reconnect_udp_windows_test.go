//go:build windows && amd64

package native

import (
	"context"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/gns"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/wire"
	"google.golang.org/protobuf/proto"
)

func TestManagedReconnectTermination(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("run server/scripts/test-network.ps1 to test the real UDP client")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(func(room string, ticket []byte) (netcode.Admission, error) {
		admission := netcode.Admission{Principal: string(ticket)}
		if room == "reconnect-expired" {
			admission.Reconnect = netcode.ReconnectRetention{Duration: 200 * time.Millisecond}
		}
		return admission, nil
	})
	endpoint, err := testSockets(t).Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	transport := &reconnectTestTransport{Endpoint: endpoint, links: make(map[netcode.Connection]reconnectTestLink),
		joins: make(map[string]reconnectTestJoins), suppressed: make(map[string]int)}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	defer server.Close()
	for _, name := range []string{"reconnect-budget", "reconnect-cancel", "reconnect-expired", "reconnect-replaced", "reconnect-native-timeout"} {
		roomConfig := netcode.DefaultRoomConfig()
		roomConfig.MaxPlayers = 1
		if _, err := server.AddRoom(name, netcode.RoomOptions{Config: roomConfig, NewWorld: lib.NewArena}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	address := fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	output, clientErr := exec.CommandContext(ctx, "dotnet", client, "reconnect-termination", address).CombinedOutput()
	cancel()
	runErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || runErr != nil {
		t.Fatalf("automatic reconnect UDP: client=%v server=%v", clientErr, runErr)
	}
	want := map[string]reconnectTestJoins{
		"reconnect-budget":         {fresh: 1, resumed: 2},
		"reconnect-cancel":         {fresh: 1},
		"reconnect-expired":        {fresh: 1, resumed: 1},
		"reconnect-replaced":       {fresh: 1, resumed: 1},
		"reconnect-missing":        {fresh: 1},
		"reconnect-native-timeout": {fresh: 1, resumed: 1},
	}
	if !maps.Equal(transport.joins, want) {
		t.Fatalf("unexpected native join attempts: %v, want %v", transport.joins, want)
	}
	for _, name := range []string{"reconnect-budget", "reconnect-cancel", "reconnect-expired"} {
		if transport.suppressed[name] == 0 {
			t.Errorf("the network fixture did not suppress any room traffic for %s", name)
		}
	}
}

type reconnectTestJoins struct{ fresh, resumed int }

type reconnectTestLink struct {
	room    string
	resumed bool
	muted   bool
}

// Keep the native socket healthy while selectively withholding application
// packets. Every join request still reaches the real room and is counted.
type reconnectTestTransport struct {
	*gns.Endpoint
	links      map[netcode.Connection]reconnectTestLink
	joins      map[string]reconnectTestJoins
	suppressed map[string]int
}

func (t *reconnectTestTransport) Read() (netcode.TransportEvent, bool, error) {
	event, ok, err := t.Endpoint.Read()
	if !ok || err != nil {
		return event, ok, err
	}
	if event.Kind == netcode.Disconnected {
		delete(t.links, event.Connection)
	}
	if event.Kind != netcode.Message || event.Unreliable || t.links[event.Connection].room != "" {
		return event, ok, err
	}
	var packet wire.Packet
	if proto.Unmarshal(event.Data, &packet) == nil && packet.GetJoin() != nil {
		join := packet.GetJoin()
		resuming := len(join.ResumeToken) != 0
		link := reconnectTestLink{room: join.Room, resumed: resuming, muted: resuming && join.Room == "reconnect-budget"}
		t.links[event.Connection] = link
		counts := t.joins[join.Room]
		if resuming {
			counts.resumed++
		} else {
			counts.fresh++
		}
		t.joins[join.Room] = counts
	}
	return event, ok, err
}

func (t *reconnectTestTransport) Send(id netcode.Connection, data []byte, delivery netcode.Delivery) (bool, error) {
	link := t.links[id]
	if link.muted {
		t.suppressed[link.room]++
		return true, nil
	}
	ok, err := t.Endpoint.Send(id, data, delivery)
	if !ok || err != nil || delivery != netcode.Reliable || link.resumed {
		return ok, err
	}
	switch link.room {
	case "reconnect-budget", "reconnect-cancel", "reconnect-expired":
		var packet wire.Packet
		if proto.Unmarshal(data, &packet) == nil && packet.GetWelcome() != nil {
			link.muted = true
			t.links[id] = link
		}
	}
	return ok, err
}
