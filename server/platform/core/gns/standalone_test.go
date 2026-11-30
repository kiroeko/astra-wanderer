//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package gns

import (
	"bytes"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/nativeabi"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ASTRA_GNS_DLL must identify the standalone build to exercise the ABI boundary.
func TestStandaloneTransport(t *testing.T) {
	path := os.Getenv("ASTRA_GNS_DLL")
	if path == "" {
		t.Skip("set ASTRA_GNS_DLL to the standalone transport DLL")
	}
	lib, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	var simABI nativeabi.Procedure
	if release, err := nativeabi.Load(path, []nativeabi.Binding{{Name: "astra_sim_abi_version", Destination: &simABI}}); err == nil {
		release()
		t.Fatal("standalone transport exports the game ABI")
	}
	server, err := lib.Listen("127.0.0.1:0", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	client, connection, err := lib.Dial(fmt.Sprintf("127.0.0.1:%d", server.Port()), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	payload := []byte("independent transport")
	wantReliable := true
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if err := client.Pump(); err != nil {
			t.Fatal(err)
		}
		event, ok, err := client.Read()
		if err != nil {
			t.Fatal(err)
		}
		if ok && event.Kind == netcode.Connected {
			if sent, err := client.Send(connection, payload, netcode.Reliable); err != nil || !sent {
				t.Fatalf("client send = %v, %v", sent, err)
			}
		}
		event, ok, err = server.Read()
		if err != nil {
			t.Fatal(err)
		}
		if ok && event.Kind == netcode.Message {
			if !bytes.Equal(event.Data, payload) || event.Unreliable == wantReliable {
				t.Fatalf("server received %q, unreliable = %v, expected reliable = %v", event.Data, event.Unreliable, wantReliable)
			}
			if !wantReliable {
				return
			}
			wantReliable = false
			if sent, err := client.Send(connection, payload, netcode.Unreliable); err != nil || !sent {
				t.Fatalf("client unreliable send = %v, %v", sent, err)
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("standalone endpoints timed out before both delivery classes")
}

func TestBridgeDisconnectReasons(t *testing.T) {
	// When both variants are provided, keep these tests in the same GNS
	// image. The Linux variants register the same descriptors with Protobuf.
	path := os.Getenv("ASTRA_GNS_DLL")
	if path == "" {
		path = os.Getenv("ASTRA_NATIVE_DLL")
	}
	if path == "" {
		t.Skip("set ASTRA_NATIVE_DLL or ASTRA_GNS_DLL to exercise the UDP bridge")
	}
	lib, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("application close", func(t *testing.T) {
		server, client, connection := connectedBridgeEndpoints(t, lib)
		server.Disconnect(connection, false)
		event := waitForBridgeEvent(t, client, netcode.Disconnected, 3*time.Second)
		if event.Reason != 1000 {
			t.Fatalf("the peer received close reason %d, want GNS application close 1000", event.Reason)
		}
	})
	t.Run("transport timeout", func(t *testing.T) {
		_, client, _ := connectedBridgeEndpoints(t, lib)
		if err := lib.SetTestConditions(0, 0, 10_000); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if err := lib.SetTestConditions(0, 0, 0); err != nil {
				t.Error(err)
			}
		})
		// The GNS keepalive interval comes before its connected timeout.
		event := waitForBridgeEvent(t, client, netcode.Disconnected, 20*time.Second)
		if event.Reason != 5003 {
			t.Fatalf("the peer received close reason %d, want GNS transport timeout 5003", event.Reason)
		}
	})
}

func connectedBridgeEndpoints(t *testing.T, lib *Library) (server, client *Endpoint, inbound netcode.Connection) {
	t.Helper()
	server, err := lib.Listen("127.0.0.1:0", 1, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	client, _, err = lib.Dial(fmt.Sprintf("127.0.0.1:%d", server.Port()), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	connected := waitForBridgeEvent(t, server, netcode.Connected, 3*time.Second)
	waitForBridgeEvent(t, client, netcode.Connected, 3*time.Second)
	return server, client, connected.Connection
}

func waitForBridgeEvent(t *testing.T, endpoint *Endpoint, kind netcode.EventKind, timeout time.Duration) netcode.TransportEvent {
	t.Helper()
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); {
		if err := endpoint.Pump(); err != nil {
			t.Fatal(err)
		}
		event, ok, err := endpoint.Read()
		if err != nil {
			t.Fatal(err)
		}
		if ok {
			if event.Kind != kind {
				t.Fatalf("received UDP event %+v, want kind %v", event, kind)
			}
			return event
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("UDP event %v did not arrive within %s", kind, timeout)
	return netcode.TransportEvent{}
}
