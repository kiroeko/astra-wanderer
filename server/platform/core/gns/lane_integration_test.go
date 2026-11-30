//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package gns

import (
	"bytes"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestBridgeOutboundLanes(t *testing.T) {
	path := os.Getenv("ASTRA_GNS_DLL")
	if path == "" {
		path = os.Getenv("ASTRA_NATIVE_DLL")
	}
	if path == "" {
		t.Skip("set ASTRA_GNS_DLL or ASTRA_NATIVE_DLL to exercise native lane configuration and send")
	}
	lib, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	server, client, connection := connectedBridgeEndpoints(t, lib)
	if _, available, err := server.LaneStatus(connection); err != nil || available {
		t.Fatalf("unconfigured lane sample = %v, %v", available, err)
	}
	if accepted, err := server.SendLane(connection, []byte{1}, netcode.Reliable, netcode.StateLane); err == nil || accepted {
		t.Fatalf("unconfigured state lane accepted message: %v, %v", accepted, err)
	}
	for range 2 {
		if err := server.ConfigureLanes(connection); err != nil {
			t.Fatal(err)
		}
	}
	if err := client.ConfigureLanes(connection); err == nil {
		t.Fatal("client endpoint configured a server-owned connection")
	}
	if _, available, err := client.LaneStatus(connection); err != nil || available {
		t.Fatalf("wrong endpoint lane sample = %v, %v", available, err)
	}

	// Retain enough traffic without acknowledgements to read the GNS lane
	// counters deterministically even if its background thread sends quickly.
	if err := lib.SetTestConditions(200, 0, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := lib.SetTestConditions(0, 0, 0); err != nil {
			t.Error(err)
		}
	})
	bulk := bytes.Repeat([]byte{'s'}, 24*1024)
	send := func(lane uint8, payload []byte) {
		t.Helper()
		if accepted, err := server.SendLane(connection, payload, netcode.Reliable, lane); err != nil || !accepted {
			t.Fatalf("send lane %d = %v, %v", lane, accepted, err)
		}
	}
	send(netcode.StateLane, bulk)
	clear(bulk)
	stateOnly, available, err := server.LaneStatus(connection)
	if err != nil || !available {
		t.Fatalf("state lane sample = %v, %v", available, err)
	}
	booked := func(lane netcode.LaneQueueStatus) int {
		return lane.PendingReliable + lane.SentUnackedReliable
	}
	if booked(stateOnly[netcode.ControlLane]) != 0 || booked(stateOnly[netcode.StateLane]) < len(bulk) {
		t.Fatalf("state send charged the wrong lane: %+v", stateOnly)
	}
	controls := []string{"control-1", "control-2"}
	for _, message := range controls {
		send(netcode.ControlLane, []byte(message))
	}
	both, available, err := server.LaneStatus(connection)
	if err != nil || !available || booked(both[netcode.ControlLane]) == 0 || booked(both[netcode.StateLane]) == 0 {
		t.Fatalf("shared connection lanes after control send = %+v, %v, %v", both, available, err)
	}

	var stateReceived bool
	nextControl := 0
	for range 3 {
		event := waitForBridgeEvent(t, client, netcode.Message, 3*time.Second)
		if event.Unreliable {
			t.Fatal("a reliable message arrived as unreliable")
		}
		if len(event.Data) == len(bulk) {
			if stateReceived || !bytes.Equal(event.Data, bytes.Repeat([]byte{'s'}, len(bulk))) {
				t.Fatal("state message was duplicated or referenced the caller's overwritten buffer")
			}
			stateReceived = true
			continue
		}
		if nextControl >= len(controls) || string(event.Data) != controls[nextControl] {
			t.Fatalf("control message %d arrived as %q", nextControl+1, event.Data)
		}
		nextControl++
	}
	if !stateReceived || nextControl != len(controls) {
		t.Fatalf("received state=%v, control count=%d", stateReceived, nextControl)
	}
}
