package backend

import (
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type idleTransport struct{}

func (idleTransport) Pump() error { return nil }
func (idleTransport) Read() (netcode.TransportEvent, bool, error) {
	return netcode.TransportEvent{}, false, nil
}
func (idleTransport) Send(netcode.Connection, []byte, netcode.Delivery) (bool, error) {
	return true, nil
}
func (idleTransport) Disconnect(netcode.Connection, bool) {}
func (idleTransport) Close() error                        { return nil }

type idleWorld struct{}

func (idleWorld) TickRate() uint32                     { return 60 }
func (idleWorld) InitialFrame() (netcode.Frame, error) { return netcode.Frame{}, nil }
func (idleWorld) Step(netcode.TickInput, netcode.History) (netcode.Frame, error) {
	return netcode.Frame{}, nil
}
func (idleWorld) Close() error { return nil }

func TestOrdinaryIdleRoomReleasesItsHostSlot(t *testing.T) {
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations, config.MaxRooms = true, 1
	server, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	rooms, err := NewRooms(server, roomdirectory.Node{ID: "idle", API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"},
		[]Mode{{Key: "idle", Options: netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}}})
	if err != nil {
		t.Fatal(err)
	}
	request := roomdirectory.CreateRoom{Name: "Unused", Mode: "idle"}
	view, err := rooms.Create(t.Context(), "owner", request, "")
	if err != nil {
		t.Fatal(err)
	}
	item := rooms.items[view.ID]
	item.idleSince = time.Now().Add(-roomIdleTimeout)
	rooms.items[view.ID] = item
	if err := rooms.Reap(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := rooms.Get(view.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expired room remained discoverable: %v", err)
	}
	if _, err := rooms.Create(t.Context(), "owner", request, ""); err != nil {
		t.Fatalf("expired room kept a host slot: %v", err)
	}
}
