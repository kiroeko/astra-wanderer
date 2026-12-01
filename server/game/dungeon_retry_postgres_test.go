package game

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresDungeonRetryCommitsOrRefundsOnce(t *testing.T) {
	store := testStore(t)
	service, pilot, _ := progressionFixture(t, store)
	ctx := t.Context()
	cost := assets.ItemStack{Key: "retry-stone", Quantity: 1}
	approval := func() dungeonRetryRecord {
		room := rand.Text()
		key := sha256.Sum256([]byte(room))
		return dungeonRetryRecord{room: room, epoch: epochKey(14), character: pilot.ID, DungeonRetryReceipt: DungeonRetryReceipt{
			DungeonRetryDecision: combat.DungeonRetryDecision{Attempt: 1, ID: hex.EncodeToString(key[:])}, Cost: cost, State: dungeonRetryPending,
		}}
	}
	stage := func(record dungeonRetryRecord, open bool) (dungeonRetryRecord, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (dungeonRetryRecord, error) {
			if _, err := assets.LockOwnedActiveCharacterTx(ctx, tx, pilot.AccountID, pilot.ID); err != nil {
				return dungeonRetryRecord{}, err
			}
			return approveDungeonRetry(ctx, tx, record, open)
		})
	}
	quantity := func() int64 {
		t.Helper()
		count, err := assets.ReadItemQuantity(ctx, store.DB(), pilot.ID, cost.Key)
		if err != nil {
			t.Fatal(err)
		}
		return count
	}
	commit := func(record dungeonRetryRecord) error {
		payload, err := json.Marshal(record.DungeonRetryDecision)
		if err != nil {
			return err
		}
		return service.CommitDungeonRetry(ctx, netcode.RoomEvents{Room: record.room, Epoch: 14,
			Events: []netcode.WorldEvent{{Kind: combat.DungeonRetriedEvent, ServerData: payload}}})
	}

	finished := approval()
	if _, err := stage(finished, false); !errors.Is(err, errDungeonRetryClosed) {
		t.Fatalf("an ongoing attempt was allowed to charge: %v", err)
	}
	if _, err := stage(finished, true); !errors.Is(err, errDungeonRetryCost) {
		t.Fatalf("insufficient funds left a charge or receipt: %v", err)
	}
	if _, err := readDungeonRetry(ctx, store.DB(), finished.room, finished.epoch, 1); !postgres.IsMissing(err) {
		t.Fatalf("the failed charge did not roll back the receipt: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, pilot.ID, "fixture", rand.Text(), nil, assets.ItemStack{Key: cost.Key, Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		staged, err := stage(finished, true)
		if err != nil || staged.ID != finished.ID || quantity() != 1 {
			t.Fatalf("repeated confirmation charged more than once: %+v (%v)", staged, err)
		}
	}
	dropped := approval()
	if _, err := stage(dropped, true); err != nil || quantity() != 0 {
		t.Fatalf("second room did not record the paid attempt: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE dungeon_retries SET check_after=clock_timestamp()
		WHERE decision_id IN ($1,$2)`, finished.ID, dropped.ID); err != nil {
		t.Fatal(err)
	}
	service.ActivityRooms = retryFixtureRoomLifetime{surviving: finished.room}
	service.SignalRoom = func(_ context.Context, room, name string, data []byte) ([]byte, error) {
		var decision combat.DungeonRetryDecision
		if room != finished.room || name != combat.DungeonRetrySignal ||
			json.Unmarshal(data, &decision) != nil || decision != finished.DungeonRetryDecision {
			t.Fatalf("maintenance delivered the wrong room decision: %q %q %s", room, name, data)
		}
		return nil, commit(finished)
	}
	for range 2 {
		if err := service.ReconcileDungeonRetries(ctx); err != nil {
			t.Fatal(err)
		}
	}
	prior, err := stage(finished, false)
	refunded, refundErr := readDungeonRetry(ctx, store.DB(), dropped.room, dropped.epoch, 1)
	if err != nil || prior.State != dungeonRetryApplied || refundErr != nil || refunded.State != dungeonRetryRefunded || quantity() != 1 {
		t.Fatalf("the two decisions did not converge independently: %+v (%v) / %+v (%v)", prior, err, refunded, refundErr)
	}
	if err := commit(dropped); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a refunded receipt was allowed to publish a new attempt: %v", err)
	}
}

type retryFixtureRoomLifetime struct {
	ActivityRooms
	surviving string
}

func (f retryFixtureRoomLifetime) ActivityAlive(_ context.Context, room string) (bool, error) {
	return room == f.surviving, nil
}
