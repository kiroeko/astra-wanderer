package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresWorldMutationFencesHostAndRollsBackEffects(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", "World owner", rand.Text(), Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, owner.ID, "Visitor", "test", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	h, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	rooms, err := NewRooms(h, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:7080", UDP: "127.0.0.1:7000"}, []Mode{{
		Key: "test", Persistent: true, Options: netcode.RoomOptions{Initial: []byte(`{}`), Config: netcode.DefaultRoomConfig(),
			NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }},
	}})
	if err != nil {
		t.Fatal(err)
	}
	rooms.store = store
	if err := rooms.EnableCluster(ctx, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rooms.ReleaseHost(context.Background()) })
	view, err := rooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "World", Mode: "test"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	instance, _ := h.Room(view.ID)
	member := MemberRoom{Room: view, room: instance}
	change := func(tx *sql.Tx, _ WorldSnapshot) (json.RawMessage, error) {
		return json.RawMessage(`{"open":true}`), assets.AddItem(ctx, tx, character.ID, ItemStack{Key: "token", Quantity: 1})
	}
	if err := rooms.updateWorld(ctx, member, func(tx *sql.Tx, world WorldSnapshot) (json.RawMessage, error) {
		if _, err := change(tx, world); err != nil {
			return nil, err
		}
		return json.RawMessage(`{`), nil
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid revision must roll back its transaction: %v", err)
	}
	if err := rooms.updateWorld(ctx, member, change); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE room_hosts SET lease_until = statement_timestamp() WHERE id = $1", rooms.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := rooms.updateWorld(ctx, member, change); !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("expired host mutated a persistent world: %v", err)
	}
	world, err := store.world(ctx, view.WorldID)
	if err != nil || world.Revision != 2 {
		t.Fatalf("persisted revision = %d: %v", world.Revision, err)
	}
	bag, err := store.Inventory(ctx, owner.ID, character.ID)
	if err != nil || len(bag.Items) != 1 || bag.Items[0] != (ItemStack{Key: "token", Quantity: 1}) {
		t.Fatalf("world and effect did not commit together: %+v, %v", bag.Items, err)
	}
}
