package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresPersonalLootGridVisibilityAndPickup(t *testing.T) {
	store := testStore(t)
	service := &Service{Store: store}
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "旅人", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	player, err := store.CreateCharacter(ctx, account.ID, "旅人", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateCharacter(ctx, account.ID, "同伴", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}

	room := "loot-grid-" + rand.Text()
	place := lootLocation{room: room, mapKey: "forest"}
	expiry := time.Now().UTC().Add(lootLifetime)
	drop := func(label, character string, x, z int32) pendingDrop {
		return pendingDrop{Loot: Loot{ID: room + "-" + label, Position: exploration.Point{X: x, Z: z}, Item: backend.ItemStack{Key: "ore", Quantity: 2}, Experience: 7},
			room: room, mapKey: place.mapKey, character: character, expiresAt: expiry}
	}
	// The observer is at (-1,-1), the last unit of cell (-1,-1).
	// (3999,3999) is the last unit of its diagonal neighbor and x=4000 is outside.
	diagonal := drop("diagonal", player.ID, 3999, 3999)
	far := drop("far", player.ID, 4000, -1)
	edge := drop("edge", player.ID, 0, -1)
	others := drop("private", other.ID, 0, -1)
	if err := service.stageDrops(ctx, []pendingDrop{diagonal, far, edge, others}); err != nil {
		t.Fatal(err)
	}
	grid := netcode.RecordGrid{CellSize: 4000, Radius: 1}
	observer := combat.WithView(netcode.ActorState{ID: 1, X: -1, Z: -1}, &combat.View{Health: 100})
	visible := func(actor netcode.ActorState, g netcode.RecordGrid, want ...string) {
		t.Helper()
		status, err := service.nearbyLoot(ctx, place, player.Profile, actor, g)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range status.Drops {
			got = append(got, d.ID)
		}
		if !slices.Equal(got, want) {
			t.Fatalf("listed drops at (%d,%d) in space %d radius %d: got %v, want %v", actor.X, actor.Z, actor.Space, g.Radius, got, want)
		}
	}
	pickUp := func(id string, actor netcode.ActorState, grid netcode.RecordGrid) (PickupReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (PickupReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, account.ID, player.ID)
			if err != nil {
				return PickupReceipt{}, err
			}
			return claimNearbyLoot(ctx, tx, place, profile.Profile, id, actor, grid, nil)
		})
	}
	reject := func(id string, actor netcode.ActorState, g netcode.RecordGrid, want error) {
		t.Helper()
		if _, err := pickUp(id, actor, g); !errors.Is(err, want) {
			t.Fatalf("pickup %s at (%d,%d) in space %d radius %d: got %v, want %v", id, actor.X, actor.Z, actor.Space, g.Radius, err, want)
		}
	}
	visible(observer, grid, diagonal.ID, edge.ID)
	reject(diagonal.ID, observer, grid, errInteractionOutOfRange)
	reject(others.ID, observer, grid, backend.ErrNotFound)

	upstairs := observer
	upstairs.Space = 1
	visible(upstairs, grid)
	reject(edge.ID, upstairs, grid, errInteractionOutOfRange)

	grid.Radius = 0
	visible(observer, grid)
	reject(edge.ID, observer, grid, errInteractionOutOfRange) // Only one unit away across the boundary.
	observer.X = 0
	visible(observer, grid, edge.ID)
	receipt, err := pickUp(edge.ID, observer, grid)
	if err != nil || receipt.ID != edge.ID || receipt.Item != edge.Item || receipt.Progress.Experience != edge.Experience {
		t.Fatalf("same-cell settlement: %+v, %v", receipt, err)
	}
	visible(observer, grid)

	place.room = "replacement-" + rand.Text()
	observer.X = 3999
	observer.Z = 3999
	place.localLive = func(id string) bool { return id == room }
	visible(observer, grid)
	reject(diagonal.ID, observer, grid, backend.ErrNotFound)
	place.localLive = func(string) bool { return false }
	place.mapKey = "chamber"
	visible(observer, grid)
	reject(diagonal.ID, observer, grid, backend.ErrNotFound)
	place.mapKey = "forest"

	// The local process cannot see a remote source room, but its directory
	// entry still confines the drop to that live instance.
	node := rand.Text()
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO room_hosts (id, incarnation, api_origin, udp_endpoint, direct_ip, lease_until)
		VALUES ($1, $2, 'http://127.0.0.1:7080', '127.0.0.1:7000', TRUE, statement_timestamp() + INTERVAL '1 minute')`, node, rand.Text()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := store.DB().ExecContext(context.Background(), "DELETE FROM room_hosts WHERE id = $1", node); err != nil {
			t.Error(err)
		}
	})
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO hosted_rooms (id, host_id, owner_id, mode_key, unlisted, snapshot)
		VALUES ($1, $2, $3, 'forest', TRUE, '{}'::jsonb)`, room, node, account.ID); err != nil {
		t.Fatal(err)
	}
	visible(observer, grid)
	reject(diagonal.ID, observer, grid, backend.ErrNotFound)
	if _, err := store.DB().ExecContext(ctx, "DELETE FROM hosted_rooms WHERE id = $1", room); err != nil {
		t.Fatal(err)
	}
	visible(observer, grid, diagonal.ID)
	receipt, err = pickUp(diagonal.ID, observer, grid)
	if err != nil || receipt.Progress.Experience != 2*diagonal.Experience {
		t.Fatalf("could not recover personal drop after its source room closed: %+v, %v", receipt, err)
	}
	visible(observer, grid)
}
