package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresStaminaRestorationOnlyConsumesOnce(t *testing.T) {
	store := testStore(t)
	s, profile, _ := progressionFixture(t, store)
	ctx := t.Context()
	user := fixtureGameSession(t, store, profile.AccountID).Identity
	repository, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	item := assets.ItemStack{Key: "stamina-tonic", Quantity: 2}
	if err := repository.CreditReward(ctx, profile.ID, "fixture", "stamina", nil, item); err != nil {
		t.Fatal(err)
	}
	first, err := s.stamina.Restore(ctx, store.DB(), user, "tonic-1", item.Key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.stamina.Restore(ctx, store.DB(), user, "tonic-1", item.Key)
	var left, right stamina.View
	if err != nil || json.Unmarshal(first, &left) != nil || json.Unmarshal(second, &right) != nil ||
		left.Balance != 360 || right.Balance != left.Balance || right.NextRecoveryAt != nil {
		t.Fatalf("restoration retry: %s and %s (%v)", first, second, err)
	}
	if _, err := s.stamina.Restore(ctx, store.DB(), user, "tonic-1", "another-item"); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("different item accepted on the same key: %v", err)
	}
	var amount int64
	if err := store.DB().QueryRowContext(ctx, "SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key=$2",
		profile.ID, item.Key).Scan(&amount); err != nil || amount != 1 {
		t.Fatalf("tonic was charged more than once: %d (%v)", amount, err)
	}
	saved, err := stamina.ReadSnapshot(ctx, store.DB(), user.ID)
	if err != nil || saved.Balance != 360 {
		t.Fatalf("overcap balance was not persisted: %+v (%v)", saved, err)
	}
}

func fixtureGameSession(t *testing.T, store *backend.Store, account string) identity.Session {
	t.Helper()
	ctx := t.Context()
	session, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (identity.Session, error) {
		return identity.IssueSession(ctx, tx, identity.Identity{Account: identity.Account{ID: account, Role: identity.Player},
			Scope: "game", SessionID: rand.Text()}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	return session
}
