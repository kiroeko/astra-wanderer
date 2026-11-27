//go:build windows && amd64

package native

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"

	netcode "github.com/kiroeko/astra-wanderer/server"
)

func TestManagedClientUDP(t *testing.T) {
	dll, client := os.Getenv("ASTRA_NATIVE_DLL"), os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if dll == "" || client == "" {
		t.Skip("set ASTRA_NATIVE_DLL and ASTRA_CLIENT_TEST_DLL or run server/test-network.ps1")
	}
	lib, err := Load(dll)
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		if string(ticket) != "player" {
			return netcode.Admission{}, errors.New("invalid test ticket")
		}
		return netcode.Admission{Principal: "player"}, nil
	})
	transport, err := lib.Listen("127.0.0.1:0", config.MaxConnections, true)
	if err != nil {
		t.Fatal(err)
	}
	server, err := netcode.NewServer(transport, config)
	if err != nil {
		transport.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	if err := lib.SetTestConditions(35, 20, 1_200); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { lib.SetTestConditions(0, 0, 0) })

	var recordA, recordB bytes.Buffer
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers = 1
	roomA, err := server.AddRoom("arena-a", netcode.RoomOptions{
		Config: roomConfig, NewWorld: lib.NewArena, Record: &recordA,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	run := make(chan error, 1)
	go func() { run <- server.Run(ctx) }()
	for {
		tick, _ := roomA.State()
		if tick > 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("server did not start advancing")
		case <-time.After(5 * time.Millisecond):
		}
	}
	roomB, err := server.AddRoom("arena-b", netcode.RoomOptions{
		Config: roomConfig, NewWorld: lib.NewArena, Record: &recordB,
	})
	if err != nil {
		t.Fatal(err)
	}
	if transport.Port() == 0 {
		t.Fatal("transport returned port zero")
	}
	address := fmt.Sprintf("127.0.0.1:%d", transport.Port())
	cmd := exec.CommandContext(ctx, "dotnet", client, "udp", address)
	output, clientErr := cmd.CombinedOutput()
	if clientErr == nil {
		if err := server.RemoveRoom("arena-b"); err != nil || !roomB.Closed() {
			t.Fatalf("remove a running room: %v", err)
		}
		newRoom, err := server.AddRoom("arena-b", netcode.RoomOptions{Config: roomConfig, NewWorld: lib.NewArena})
		if err != nil {
			t.Fatal(err)
		}
		if newRoom.Epoch() == roomB.Epoch() {
			t.Fatal("replacement reused the old room epoch")
		}
	}
	cancel()
	runErr := <-run
	t.Logf("%s", output)
	if clientErr != nil || runErr != nil {
		t.Fatalf("cross-language UDP failed: client=%v server=%v", clientErr, runErr)
	}
	var hitsA, hitsB, appliedA int
	stopA, _ := roomA.State()
	stopB, _ := roomB.State()
	a, err := netcode.Replay(bytes.NewReader(recordA.Bytes()), lib.NewArena, func(_ netcode.Tick, frame netcode.Frame) error {
		for _, applied := range frame.CommandApplied {
			if applied {
				appliedA++
			}
		}
		for _, event := range frame.Events {
			if event.Kind == 2 && event.Source < ArenaNPC {
				hitsA++
			}
		}
		return nil
	})
	if err != nil || a != stopA || hitsA != 1 || appliedA != 3 {
		t.Fatalf("room A replay tick=%d/%d, hits=%d, commands=%d, error=%v", a, stopA, hitsA, appliedA, err)
	}
	b, err := netcode.Replay(bytes.NewReader(recordB.Bytes()), lib.NewArena, func(_ netcode.Tick, frame netcode.Frame) error {
		for _, event := range frame.Events {
			if event.Kind == 2 && event.Source < ArenaNPC {
				hitsB++
			}
		}
		return nil
	})
	if err != nil || b != stopB || hitsB != 0 {
		t.Fatalf("room B replay tick=%d/%d, hits=%d, error=%v", b, stopB, hitsB, err)
	}
	t.Logf("replayed all %d and %d native ticks, with exactly one melee hit", a, b)
}
