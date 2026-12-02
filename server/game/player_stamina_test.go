package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestStaminaRegenerationUsesElapsedTimeAndPhaseBoundaries(t *testing.T) {
	start := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rules := defaultStaminaRules()
	state := staminaBalance{SettledAt: start}
	if got := rules.settle(state, start.Add(216*time.Second-time.Millisecond)); got.Balance != 0 {
		t.Fatalf("awarded before the next point: %+v", got)
	}
	partial := rules.settle(state, start.Add(120*time.Second))
	if next := rules.view(partial).NextRecoveryAt; next == nil || !next.Equal(start.Add(216*time.Second)) {
		t.Fatalf("fractional progress was lost: %+v", next)
	}
	if got := rules.settle(partial, start.Add(216*time.Second)); got.Balance != 1 || got.Progress != 0 {
		t.Fatalf("elapsed time did not produce the point: %+v", got)
	}
	if got := rules.settle(state, start.Add(24*time.Hour)); got.Balance != 300 || got.Progress != 0 {
		t.Fatalf("natural cap was bypassed offline: %+v", got)
	}
	rules.Phases = []StaminaPhase{{StartsAt: start.Add(time.Hour), StaminaRate: StaminaRate{NaturalCap: 350, DailyRecovery: 480}}}
	capped := staminaBalance{Balance: 300, SettledAt: start}
	if got := rules.settle(capped, start.Add(63*time.Minute)); got.Balance != 301 {
		t.Fatalf("policy change recovered time from the old capped phase: %+v", got)
	}
	capped.Balance = 400
	if got := rules.settle(capped, start.Add(24*time.Hour)); got.Balance != 400 || got.Progress != 0 {
		t.Fatalf("natural recovery changed overcap stamina: %+v", got)
	}
}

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
	first, err := s.restoreStamina(ctx, user, "tonic-1", item.Key)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.restoreStamina(ctx, user, "tonic-1", item.Key)
	var left, right StaminaView
	if err != nil || json.Unmarshal(first, &left) != nil || json.Unmarshal(second, &right) != nil ||
		left.Balance != 360 || right.Balance != left.Balance || right.NextRecoveryAt != nil {
		t.Fatalf("restoration retry: %s and %s (%v)", first, second, err)
	}
	if _, err := s.restoreStamina(ctx, user, "tonic-1", "another-item"); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("different item accepted on the same key: %v", err)
	}
	var amount int64
	if err := store.DB().QueryRowContext(ctx, "SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key=$2",
		profile.ID, item.Key).Scan(&amount); err != nil || amount != 1 {
		t.Fatalf("tonic was charged more than once: %d (%v)", amount, err)
	}
	saved, _, err := readStamina(ctx, store.DB(), user.ID, false)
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
