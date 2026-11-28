//go:build windows && amd64

package gns

import (
	"bytes"
	"fmt"
	"os"
	"syscall"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/netcode"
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
	if err := syscall.NewLazyDLL(path).NewProc("astra_sim_abi_version").Find(); err == nil {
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
