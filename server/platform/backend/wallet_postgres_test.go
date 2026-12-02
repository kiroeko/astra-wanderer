package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"testing"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func goldWalletDelta(amount int64) WalletAmounts {
	if amount == 0 {
		return nil
	}
	return WalletAmounts{GoldCurrency: amount}
}

func positiveBalances(amounts WalletAmounts) assets.WalletBalances {
	result := make(assets.WalletBalances, len(amounts))
	for key, amount := range amounts {
		result[key] = uint64(amount)
	}
	return result
}

func applyWalletAndRecord(ctx context.Context, tx *sql.Tx, character, source, receipt string, deltas WalletAmounts) ([]WalletChange, error) {
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return nil, err
	}
	changes, err := writer.AdjustWallet(ctx, GoldCurrency, source, receipt, deltas)
	return changes, economyapp.AssetError(err)
}

func creditReward(ctx context.Context, tx *sql.Tx, character, source, receipt string, credits WalletAmounts, item ItemStack) error {
	writer, err := assets.LockCharacterTx(ctx, tx, character)
	if err != nil {
		return err
	}
	return economyapp.AssetError(writer.CreditReward(ctx, GoldCurrency, source, receipt, credits, item))
}

func TestPostgresWalletCapacityAndLedgerAtomicity(t *testing.T) {
	first, second, ctx := testPostgresStore(t), testPostgresStore(t), t.Context()
	character := accountPurgeTestCharacter(t, first, "Wallet capacity")
	apply := func(store *Store, receipt string, deltas WalletAmounts) error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) ([]WalletChange, error) {
			writers, _, err := economyapp.LockCharacterOwners(ctx, tx, []string{character.ID})
			if err != nil {
				return nil, err
			}
			changes, err := writers.For(character.ID).AdjustWallet(ctx, GoldCurrency, "wallet-fixture", receipt, deltas)
			return changes, economyapp.AssetError(err)
		})
		return err
	}
	read := func(store *Store) assets.WalletBalances {
		t.Helper()
		got, err := store.Inventory(ctx, character.AccountID, character.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.Currencies
	}

	seed := make(WalletAmounts, maxWalletCurrencies-1)
	for index := range maxWalletCurrencies - 1 {
		seed[fmt.Sprintf("credit-%02d", index)] = 7
	}
	if err := apply(first, "seed", seed); err != nil {
		t.Fatal(err)
	}
	if err := apply(second, "no-extra-credit", WalletAmounts{"overflow": 9}); !errors.Is(err, ErrConflict) {
		t.Fatalf("reserved gold slot was occupied by another currency: %v", err)
	}
	if err := apply(second, "gold-payout", WalletAmounts{GoldCurrency: 100}); err != nil {
		t.Fatal(err)
	}
	if err := apply(first, "swap", WalletAmounts{"credit-00": -7, "replacement": 5}); err != nil {
		t.Fatal(err)
	}
	expected := positiveBalances(seed)
	delete(expected, "credit-00")
	expected[GoldCurrency], expected["replacement"] = 100, 5
	if got := read(second); !maps.Equal(got, expected) {
		t.Fatalf("wallet replacement failed: %v", got)
	}
	// A reused receipt with different terms is rejected before changing balances.
	if err := apply(second, "swap", WalletAmounts{"replacement": 1}); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate ledger event was not rejected: %v", err)
	}
	if got := read(first); !maps.Equal(got, expected) {
		t.Fatalf("uncommitted ledger write changed wallet: %v", got)
	}

	start, results := make(chan struct{}), make(chan error, 2)
	for index, store := range []*Store{first, second} {
		go func() {
			<-start
			results <- apply(store, fmt.Sprintf("checkout-%d", index), WalletAmounts{"replacement": -5})
		}()
	}
	close(start)
	left, right := <-results, <-results
	if left != nil {
		left, right = right, left
	}
	if left != nil || !errors.Is(right, ErrConflict) {
		t.Fatalf("two workers spent the same balance: %v, %v", left, right)
	}
	delete(expected, "replacement")
	if got := read(second); !maps.Equal(got, expected) {
		t.Fatalf("wallet totals after concurrent spend: %v", got)
	}
	ledger, err := economyapp.ReadLedger(ctx, first.db, character.ID, 0)
	if err != nil || len(ledger) != 4 || !maps.Equal(ledger[0].CurrencyDeltas, WalletAmounts{"replacement": -5}) ||
		!maps.Equal(ledger[1].CurrencyDeltas, WalletAmounts{"replacement": 5, "credit-00": -7}) ||
		!maps.Equal(ledger[3].CurrencyDeltas, seed) {
		t.Fatalf("signed ledger disagrees with committed changes: %+v (%v)", ledger, err)
	}
}
