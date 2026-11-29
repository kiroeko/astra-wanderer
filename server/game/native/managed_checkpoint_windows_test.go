//go:build windows && amd64

package native

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestManagedCheckpointReconnectReplaysAcknowledgedTraffic(t *testing.T) {
	client := os.Getenv("ASTRA_CLIENT_TEST_DLL")
	if client == "" || os.Getenv("ASTRA_NATIVE_DLL") == "" {
		t.Skip("build the managed fixture and the native bridge")
	}
	lib, sockets := expeditionLibrary(t), testSockets(t)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	config := netcode.DefaultServerConfig(func(_ string, ticket []byte) (netcode.Admission, error) {
		return netcode.Admission{Principal: string(ticket)}, nil
	})
	newServer := func() (*netcode.Server, string) {
		t.Helper()
		endpoint, err := sockets.Listen("127.0.0.1:0", config.MaxConnections, true)
		if err != nil {
			t.Fatal(err)
		}
		server, err := netcode.NewServer(endpoint, config)
		if err != nil {
			endpoint.Close()
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = server.Close() })
		return server, fmt.Sprintf("127.0.0.1:%d", endpoint.Port())
	}
	original, source := newServer()
	destination, replacement := newServer()
	const roomID = "sdk-recovery"
	roomConfig := netcode.DefaultRoomConfig()
	roomConfig.MaxPlayers, roomConfig.InputQueueSize = 2, 4
	options := netcode.RoomOptions{Config: roomConfig, Ruleset: ArenaRuleset,
		NewWorld: lib.NewArena, Recovery: &netcode.RoomRecovery{}}
	room, err := original.AddRoom(roomID, options)
	if err != nil {
		t.Fatal(err)
	}
	sourceCtx, stopSource := context.WithCancel(ctx)
	defer stopSource()
	sourceDone := make(chan error, 1)
	go func() { sourceDone <- original.Run(sourceCtx) }()

	command := exec.CommandContext(ctx, "dotnet", client, "checkpoint-reconnect", source, replacement)
	stdin, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	command.Stderr = &stderr
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if command.ProcessState == nil {
			_ = command.Process.Kill()
			_ = command.Wait()
		}
	}()
	scanner := bufio.NewScanner(stdout)
	read := func(marker string) {
		t.Helper()
		for scanner.Scan() {
			if strings.TrimSpace(scanner.Text()) == marker {
				return
			}
			t.Log(scanner.Text())
		}
		wait := command.Wait()
		t.Fatalf("waiting for %s: %v / %v\n%s", marker, scanner.Err(), wait, stderr.String())
	}
	write := func(line string) {
		t.Helper()
		if _, err := io.WriteString(stdin, line+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	read("CAPTURE")
	checkpoint, err := room.Checkpoint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	write("CAPTURED")
	read("TRANSFER")
	stopSource()
	if err := <-sourceDone; err != nil {
		t.Fatal(err)
	}
	read("WAITING")
	options.Recovery = &netcode.RoomRecovery{Checkpoint: checkpoint}
	if _, err := destination.AddRoom(roomID, options); err != nil {
		t.Fatal(err)
	}
	write("PUBLISHED")
	read("DIALING")
	go destination.Run(ctx)
	read("RECOVERED")
	_ = stdin.Close()
	for scanner.Scan() {
		t.Log(scanner.Text())
	}
	if err := command.Wait(); err != nil {
		t.Fatalf("managed recovery: %v\n%s", err, stderr.String())
	}
}
