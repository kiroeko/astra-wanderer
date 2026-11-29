package backend

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestOpaqueModeMetadataAndLinkedRooms(t *testing.T) {
	cfg := netcode.DefaultServerConfig(nil)
	cfg.RequireReservations = true
	host, err := netcode.NewServer(idleTransport{}, cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	stopped := make(chan error, 1)
	go func() { stopped <- host.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-stopped; err != nil {
			t.Error(err)
		}
	}()
	options := netcode.RoomOptions{Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}
	const metadata = `{"board":{"columns":7,"rows":5}}`
	public := json.RawMessage(metadata)
	rooms, err := NewRooms(host, roomdirectory.Node{ID: "one", API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"}, []Mode{
		{Key: "lobby", Name: "Lobby", Options: options, PublicMap: public},
		{Key: "table", Name: "Table", Parent: "lobby", Options: options},
	})
	if err != nil {
		t.Fatal(err)
	}
	public[0] = 'x' // The mode catalog owns a copy.
	if modes := rooms.Modes(); len(modes) != 1 || modes[0].Name != "Lobby" {
		t.Fatalf("public modes: %+v", modes)
	}
	if _, err := rooms.Create(ctx, "owner", roomdirectory.CreateRoom{Name: "Private table", Mode: "table"}, ""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("direct entry into a linked mode: %v", err)
	}
	lobby, err := rooms.Create(ctx, "owner", roomdirectory.CreateRoom{Name: "Open lobby", Mode: "lobby"}, "")
	if err != nil {
		t.Fatal(err)
	}
	table, err := rooms.linkedRoom(ctx, lobby, "table")
	if err != nil {
		t.Fatal(err)
	}
	back, err := rooms.linkedRoom(ctx, table, "lobby")
	if err != nil || back.ID != lobby.ID || table.ParentRoom != lobby.ID {
		t.Fatalf("linked room round trip: table=%+v lobby=%+v err=%v", table, back, err)
	}
	character := Character{Profile: characters.Profile{ID: "guest", AccountID: "owner", Save: CharacterSave{Data: json.RawMessage(`{}`)}}}
	grants, err := rooms.Reserve(ctx, lobby.ID, []Character{character})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(grants[0])
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Data json.RawMessage `json:"map"`
	}
	if err := json.Unmarshal(payload, &reply); err != nil || string(reply.Data) != metadata {
		t.Fatalf("unexpected admission metadata: %s (%v)", payload, err)
	}
	if err := rooms.WithMember(lobby.ID, "owner", "guest", func(MemberRoom) error {
		t.Fatal("a pending reservation was allowed to run a member command")
		return nil
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("pending seat authorization: %v", err)
	}
}
