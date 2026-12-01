package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldWriteRejectsRevokedSession(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	mode := Mode{Key: "world-write-auth", Persistent: true, Options: netcode.RoomOptions{
		Initial: []byte(`{}`), Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil },
	}}
	rooms, view, login, character := connectWorldWriter(t, ctx, store, mode)
	if err := store.Logout(ctx, login.Identity); err != nil {
		t.Fatal(err)
	}
	if err := rooms.WithMember(view.ID, login.ID, character.ID, func(MemberRoom) error { return nil }); err != nil {
		t.Fatalf("test requires the revoked login's seat to remain connected: %v", err)
	}
	receipt := rand.Text()
	err := rooms.WithMember(view.ID, login.ID, character.ID, func(member MemberRoom) error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			profile, err := rooms.LockPublicMemberCharacter(ctx, tx, member, login.Identity, character.ID)
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, creditReward(ctx, tx, profile.ID, "world-test", receipt, nil, ItemStack{Key: "revoked-seat-token", Quantity: 1})
		})
		return err
	})
	if !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked login was allowed to claim an award from a connected seat: %v", err)
	}
	var credited bool
	if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM asset_ledger
		WHERE character_id=$1 AND source='world-test' AND receipt_id=$2)`, character.ID, receipt).Scan(&credited); err != nil || credited {
		t.Fatalf("revoked seat left an asset receipt: %v (%v)", credited, err)
	}
	if err := rooms.UpdatePublicMemberWorld(ctx, view.ID, login.Identity, character.ID, mode.Key,
		func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error) {
			return json.RawMessage(`{"changed":true}`), nil
		}); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("revoked login was allowed to edit the world: %v", err)
	}
	saved, err := store.world(ctx, view.WorldID)
	if err != nil || saved.Revision != 1 {
		t.Fatalf("revoked login advanced the world: %+v (%v)", saved, err)
	}
}

func TestPostgresWorldWriteRollsBackAndProjectionConverges(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 14*time.Second)
	defer cancel()
	updates := make(chan netcode.WorldStateInput, 4)
	mode := Mode{Key: "world-write-projection", Persistent: true, Options: netcode.RoomOptions{
		Initial: []byte(`{}`), Config: netcode.DefaultRoomConfig(),
		NewWorld: func([]byte) (netcode.World, error) { return observedWorldSave{updates: updates}, nil },
	}}
	rooms, view, login, character := connectWorldWriter(t, ctx, store, mode)
	// A valid login on the same account cannot write through a session-bound seat.
	other := login.Identity
	other.SessionID = rand.Text()
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (Session, error) {
		return issueSession(ctx, tx, other, "")
	}); err != nil {
		t.Fatal(err)
	}
	if err := rooms.UpdatePublicMemberWorld(ctx, view.ID, other, character.ID, mode.Key,
		func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error) {
			t.Error("a different session reached the world mutation callback")
			return nil, nil
		}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("different login for the same account accessed the bound seat: %v", err)
	}
	caller := login.Identity
	receipt := rand.Text()
	item := ItemStack{Key: "world-token", Quantity: 1}
	write := func() error {
		return rooms.UpdatePublicMemberWorld(ctx, view.ID, caller, character.ID, mode.Key,
			func(tx *sql.Tx, _ worlds.Snapshot) (json.RawMessage, error) {
				var exists bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM asset_ledger
					WHERE character_id=$1 AND source='world-test' AND receipt_id=$2)`, character.ID, receipt).Scan(&exists); err != nil || exists {
					return nil, err
				}
				return json.RawMessage(`{"open":true}`), creditReward(ctx, tx, character.ID, "world-test", receipt, nil, item)
			})
	}
	assertStored := func(revision uint64, count int) {
		t.Helper()
		saved, err := store.world(ctx, view.WorldID)
		if err != nil || saved.Revision != revision {
			t.Fatalf("want world revision %d, got %+v (%v)", revision, saved, err)
		}
		inventory, err := store.Inventory(ctx, caller.ID, character.ID)
		if err != nil || len(inventory.Items) != count || count == 1 && inventory.Items[0] != item {
			t.Fatalf("unexpected inventory %+v (%v)", inventory.Items, err)
		}
		var received int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM asset_ledger WHERE character_id=$1
			AND source='world-test' AND receipt_id=$2`, character.ID, receipt).Scan(&received); err != nil || received != count {
			t.Fatalf("unexpected receipt count %d (%v)", received, err)
		}
	}
	constraint := "world_write_fixture_" + strings.ToLower(rand.Text())
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE world_states ADD CONSTRAINT %s
		CHECK (id <> '%s' OR revision <> 2) NOT VALID`, constraint, view.WorldID)); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = store.db.ExecContext(context.Background(), `ALTER TABLE world_states DROP CONSTRAINT IF EXISTS `+constraint)
	}()
	if err := writeBehindCharacterLock(t, ctx, store, view.WorldID, character.ID, write); SQLState(err) != "23514" {
		t.Fatalf("expected the save to fail after the callback: %v", err)
	}
	assertStored(1, 0)
	select {
	case update := <-updates:
		t.Fatalf("failed transaction produced a projection: %+v", update)
	default:
	}
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE world_states DROP CONSTRAINT `+constraint); err != nil {
		t.Fatal(err)
	}

	expectProjection := func(revision uint64, wantOpen bool, started time.Time) {
		t.Helper()
		select {
		case update := <-updates:
			var state struct{ Open *bool }
			if err := json.Unmarshal(update.Data, &state); err != nil || update.Revision != revision || state.Open == nil || *state.Open != wantOpen {
				t.Fatalf("wanted world revision %d and open=%t, got %+v (%v)", revision, wantOpen, update, err)
			}
			t.Logf("world revision %d observed after %s", revision, time.Since(started).Round(time.Millisecond))
		case <-ctx.Done():
			t.Fatalf("room did not apply world revision %d: %v", revision, ctx.Err())
		}
	}
	started := time.Now()
	if err := write(); err != nil {
		t.Fatal(err)
	}
	expectProjection(2, true, started)
	if err := write(); err != nil {
		t.Fatal(err)
	}
	assertStored(2, 1)
	// Commit a revision through the storage owner without submitting an in-process offer.
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		saved, err := worlds.LockTx(ctx, tx, view.WorldID)
		if err != nil {
			return worlds.Snapshot{}, err
		}
		return worlds.SaveTx(ctx, tx, saved, json.RawMessage(`{"open":false}`))
	}); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	maintenance, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		runMaintenanceJob(maintenance, nil, func(work context.Context) {
			if err := rooms.refreshWorlds(work); err != nil && maintenance.Err() == nil {
				t.Errorf("refresh stored worlds: %v", err)
			}
		})
	}()
	defer func() { stop(); <-done }()
	expectProjection(3, false, started)
	assertStored(3, 1)
}

func connectWorldWriter(t *testing.T, ctx context.Context, store *Store, mode Mode) (*Rooms, roomdirectory.RoomView, Session, Character) {
	t.Helper()
	rooms, _, transport := lateRoomTestHost(t, ctx, store, rand.Text()+rand.Text(), mode, "", nil)
	login, character := roomTestPlayer(t, ctx, store)
	character.roomAccess = roomAccessFor(login.Identity)
	view, err := rooms.Create(ctx, login.ID, roomdirectory.CreateRoom{Name: "World", Mode: mode.Key}, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	grants, err := rooms.Reserve(ctx, view.ID, []Character{character})
	if err != nil {
		t.Fatal(err)
	}
	transport.join(t, ctx, 1, grants[0])
	return rooms, view, login, character
}

func writeBehindCharacterLock(t *testing.T, ctx context.Context, store *Store, world, character string, write func() error) error {
	t.Helper()
	blocker, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	if _, err := assets.LockCharacterTx(ctx, blocker, character); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err := blocker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- write() }()
	for {
		var waiting bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("world write did not wait for the character lock: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(5 * time.Millisecond):
		}
	}
	var locked string
	if err := blocker.QueryRowContext(ctx, `SELECT id FROM world_states WHERE id=$1 FOR UPDATE NOWAIT`, world).Scan(&locked); err != nil {
		t.Fatalf("world write locked the save before locking the character: %v", err)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type observedWorldSave struct {
	lateRoomWorld
	updates chan<- netcode.WorldStateInput
}

func (w observedWorldSave) Step(input netcode.TickInput, history netcode.History) (netcode.Frame, error) {
	if input.WorldState != nil {
		select {
		case w.updates <- *input.WorldState:
		default:
			return netcode.Frame{}, errors.New("unexpected world projection traffic")
		}
	}
	return w.lateRoomWorld.Step(input, history)
}

func TestPostgresWorldMutationFencesHostAndRollsBackEffects(t *testing.T) {
	store := testPostgresStore(t)
	ctx := t.Context()
	owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "World owner", Password: rand.Text()}, Player)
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
	if err := publishTestCluster(ctx, rooms, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rooms.ReleaseHost(context.Background()) })
	view, err := rooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "World", Mode: "test"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	instance, _ := h.Room(view.ID)
	member := MemberRoom{Room: view, room: instance}
	change := func(tx *sql.Tx, _ worlds.Snapshot) (json.RawMessage, error) {
		return json.RawMessage(`{"open":true}`), creditReward(ctx, tx, character.ID, "world-test", rand.Text(), nil, ItemStack{Key: "token", Quantity: 1})
	}
	// The input fits exactly, but PostgreSQL adds a space after the colon.
	expandsInStorage := `{"note":"` + strings.Repeat("x", netcode.MaxWorldStateBytes-len(`{"note":""}`)) + `"}`
	for _, input := range []struct{ name, data string }{
		{"malformed JSON", `{`},
		{"array", `[]`},
		{"null", `null`},
		{"canonical size", expandsInStorage},
	} {
		if err := rooms.updateWorld(ctx, member, nil, func(tx *sql.Tx, world worlds.Snapshot) (json.RawMessage, error) {
			if _, err := change(tx, world); err != nil {
				return nil, err
			}
			return json.RawMessage(input.data), nil
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid revision (%s) must roll back its transaction: %v", input.name, err)
		}
	}
	if err := rooms.updateWorld(ctx, member, nil, change); err != nil {
		t.Fatal(err)
	}
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (worlds.Snapshot, error) {
		return worlds.SaveTx(ctx, tx, worlds.Snapshot{ID: view.WorldID, Revision: 1}, json.RawMessage(`{}`))
	}); !errors.Is(err, worlds.ErrConflict) {
		t.Fatalf("stale world revision was accepted: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, "UPDATE room_hosts SET lease_until = statement_timestamp() WHERE id = $1", rooms.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := rooms.updateWorld(ctx, member, nil, change); !errors.Is(err, roomdirectory.ErrUnavailable) {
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

	if _, err := store.DB().ExecContext(ctx, `UPDATE world_states SET revision = $2::numeric WHERE id = $1`,
		world.ID, strconv.FormatUint(math.MaxUint64-1, 10)); err != nil {
		t.Fatal(err)
	}
	advance := func(tx *sql.Tx) (worlds.Snapshot, error) {
		prior, err := worlds.LockTx(ctx, tx, world.ID)
		if err != nil {
			return worlds.Snapshot{}, err
		}
		return worlds.SaveTx(ctx, tx, prior, json.RawMessage(`{"open":true}`))
	}
	if saved, err := InTx(ctx, store, advance); err != nil || saved.Revision != math.MaxUint64 {
		t.Fatalf("final representable revision = %d: %v", saved.Revision, err)
	}
	if _, err := InTx(ctx, store, advance); !errors.Is(err, worlds.ErrConflict) {
		t.Fatalf("maximum revision was allowed to wrap: %v", err)
	}
	if saved, err := store.world(ctx, world.ID); err != nil || saved.Revision != math.MaxUint64 {
		t.Fatalf("stored maximum revision = %d: %v", saved.Revision, err)
	}
}
