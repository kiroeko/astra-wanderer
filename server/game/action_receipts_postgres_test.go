package game

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/farm"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// The room fixture supplies the live member and injects a stale world revision
// at the final SQL write. The production game writes its receipt and rewards.
type receiptWorld struct {
	store    *backend.Store
	id       string
	member   RoomObservation
	failSave bool
}

func (f *receiptWorld) update(ctx context.Context, authorize func(*sql.Tx) error, mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	_, err := backend.InTx(ctx, f.store, func(tx *sql.Tx) (struct{}, error) {
		if authorize != nil {
			if err := authorize(tx); err != nil {
				return struct{}{}, err
			}
		}
		snapshot, err := worlds.LockTx(ctx, tx, f.id)
		if err != nil {
			return struct{}{}, err
		}
		data, err := mutate(tx, snapshot)
		if err != nil || data == nil {
			return struct{}{}, err
		}
		if f.failSave {
			snapshot.Revision++
		}
		_, err = worlds.SaveTx(ctx, tx, snapshot, data)
		return struct{}{}, backend.WorldStateError(err)
	})
	return err
}

func (f *receiptWorld) UpdatePublicMemberWorld(ctx context.Context, _ string, caller backend.Identity, character, _ string,
	mutate func(*sql.Tx, worlds.Snapshot) (json.RawMessage, error)) error {
	// Farm holdings are protected by the asset lock throughout the write.
	return f.update(ctx, func(tx *sql.Tx) error {
		_, err := backend.LockCharacterInTx(ctx, tx, caller.ID, character)
		return err
	}, mutate)
}

func (f *receiptWorld) UpdatePersonalMemberWorld(ctx context.Context, _ string, _ backend.Identity, _ string,
	mutate func(*sql.Tx, worlds.Snapshot, RoomObservation, worlds.MemberAccess) (json.RawMessage, error)) error {
	return f.update(ctx, nil, func(tx *sql.Tx, world worlds.Snapshot) (json.RawMessage, error) {
		return mutate(tx, world, f.member, worlds.MemberAccess{CanEdit: true})
	})
}

func TestPostgresGameplayReceiptsRollBackAndReplay(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Receipt fixture", Password: rand.Text()}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "Receipt fixture", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	caller := backend.Identity{Account: account}
	newWorld := func(t *testing.T, mode string, personal bool, state []byte) worlds.Snapshot {
		t.Helper()
		world, err := backend.InTx(ctx, store, func(tx *sql.Tx) (worlds.Snapshot, error) {
			return worlds.CreateTx(ctx, tx, account.ID, mode, personal, state)
		})
		if err != nil {
			t.Fatal(err)
		}
		return world
	}
	assertWorld := func(t *testing.T, expected worlds.Snapshot, revision uint64) {
		t.Helper()
		var current uint64
		var state []byte
		if err := store.DB().QueryRowContext(ctx, `SELECT revision, state_data FROM world_states WHERE id=$1`, expected.ID).
			Scan(&current, &state); err != nil || current != revision || revision == expected.Revision && !bytes.Equal(state, expected.Data) {
			t.Fatalf("world revision or data diverged: revision=%d data=%s (%v)", current, state, err)
		}
	}

	t.Run("farm", func(t *testing.T) {
		if err := RegisterFarmConfig(ctx, store.Configs); err != nil {
			t.Fatal(err)
		}
		state, err := json.Marshal(farm.State{Plots: map[string]farm.Crop{
			"1": {Planter: character.ID, ReadyAt: time.Now().Add(-time.Hour)},
		}})
		if err != nil {
			t.Fatal(err)
		}
		world := newWorld(t, farm.Mode, false, state)
		room := &receiptWorld{store: store, id: world.ID, failSave: true}
		service := Service{Store: store, Configs: store.Configs, FarmWorld: room}
		key := rand.Text()
		harvest := func(plot string) (FarmReceipt, error) {
			return service.farmAction(ctx, "farm-room", caller, plot, key, farmOperation{Character: character.ID, Operation: "harvest"})
		}
		if _, err := harvest("1"); !errors.Is(err, backend.ErrConflict) {
			t.Fatalf("expected world write to fail after harvest: %v", err)
		}
		assertWorld(t, world, world.Revision)
		assertPayout := func(want int) {
			t.Helper()
			var receipts, ledger, quantity int
			err := store.DB().QueryRowContext(ctx, `SELECT (SELECT count(*) FROM farm_actions WHERE world_id=$1 AND request_id=$2),
				(SELECT count(*) FROM asset_ledger WHERE character_id=$3 AND source='farm'),
				COALESCE((SELECT quantity FROM item_stacks WHERE character_id=$3 AND item_key='farm-turnip'),0)`,
				world.ID, key, character.ID).Scan(&receipts, &ledger, &quantity)
			if err != nil || receipts != want || ledger != want || quantity != want {
				t.Fatalf("harvest receipt, ledger or quantity diverged: %d %d %d (%v)", receipts, ledger, quantity, err)
			}
		}
		assertPayout(0)
		room.failSave = false
		first, err := harvest("1")
		if err != nil || first.Reward == nil {
			t.Fatalf("same key failed after rollback: %+v (%v)", first, err)
		}
		retry, err := harvest("1")
		if err != nil || retry.Reward == nil || first.ID != retry.ID || first.Revision != retry.Revision || *first.Reward != *retry.Reward {
			t.Fatalf("retry lost harvest receipt: %+v (%v)", retry, err)
		}
		if _, err := harvest("2"); !errors.Is(err, backend.ErrConflict) {
			t.Fatalf("same key accepted a different plot: %v", err)
		}
		assertWorld(t, world, world.Revision+1)
		assertPayout(1)
	})

	t.Run("mechanism", func(t *testing.T) {
		layout := &exploration.Layout{Key: "receipt-map", Name: "Receipt map", Capacity: 2,
			Bounds: exploration.Rect{Min: exploration.Point{X: -4000, Z: -4000}, Max: exploration.Point{X: 4000, Z: 4000}},
			Guards: []exploration.Point{{X: 1000, Z: 1000}}, DetectionRange: 500,
			WorldObjects: []exploration.WorldObject{{Key: "lever-a", Name: "Lever A", Radius: 100, ResetGroup: "joint-levers"}, {Key: "lever-b", Name: "Lever B", Radius: 100}},
		}
		world := newWorld(t, layout.Key, true, []byte(`{}`))
		room := &receiptWorld{store: store, id: world.ID, failSave: true, member: RoomObservation{
			Mode: layout.Key, Personal: true, WorldID: world.ID,
			HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1}, &combat.View{Health: 100}),
		}}
		service := Service{Store: store, PersonalWorld: room, layouts: map[string]*exploration.Layout{layout.Key: layout}}
		key := rand.Text()
		activate := func(object string) (exploration.MechanismReceipt, error) {
			return service.activateWorldObject(ctx, "expedition-room", caller, character.ID, object, key)
		}
		if _, err := activate("lever-a"); !errors.Is(err, backend.ErrConflict) {
			t.Fatalf("expected world write to fail after recording mechanism: %v", err)
		}
		assertWorld(t, world, world.Revision)
		var receipts int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM expedition_object_actions WHERE world_id=$1 AND request_id=$2`,
			world.ID, key).Scan(&receipts); err != nil || receipts != 0 {
			t.Fatalf("failed mechanism left receipt: %d (%v)", receipts, err)
		}
		room.failSave = false
		first, err := activate("lever-a")
		if err != nil || !first.Active || first.Revision != world.Revision+1 {
			t.Fatalf("retry failed to activate mechanism: %+v (%v)", first, err)
		}
		if replay, err := activate("lever-a"); err != nil || first != replay {
			t.Fatalf("retry lost mechanism receipt: %+v (%v)", replay, err)
		}
		if _, err := activate("lever-b"); !errors.Is(err, backend.ErrConflict) {
			t.Fatalf("same key accepted a different mechanism: %v", err)
		}
		assertWorld(t, world, world.Revision+1)
		reset := func() (exploration.MechanismReceipt, error) {
			return service.resetWorldPuzzle(ctx, "expedition-room", caller, character.ID, "joint-levers", "receipt-reset")
		}
		room.failSave = true
		if _, err := reset(); !errors.Is(err, backend.ErrConflict) {
			t.Fatalf("a failed puzzle revision returned %v", err)
		}
		opened, err := exploration.ReadOpenMechanisms(ctx, store.DB(), world.ID, layout.Key)
		if err != nil || !opened["lever-a"] {
			t.Fatalf("failed reset touched the puzzle: %+v (%v)", opened, err)
		}
		room.failSave = false
		cleared, err := reset()
		if err != nil || cleared.Active || cleared.Revision != world.Revision+2 {
			t.Fatalf("retry could not reset the puzzle: %+v (%v)", cleared, err)
		}
		if again, err := reset(); err != nil || again != cleared {
			t.Fatalf("same request reset again: %+v (%v)", again, err)
		}
		key = rand.Text()
		reattempt, err := activate("lever-a")
		if err != nil || !reattempt.Active || reattempt.Revision != world.Revision+3 {
			t.Fatalf("reset mechanism could not be used again: %+v (%v)", reattempt, err)
		}
	})
}
