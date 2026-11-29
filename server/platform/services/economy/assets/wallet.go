// Package assets stores wallet balances and immutable asset ledger entries.
package assets

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const (
	MaxWalletBalance    = 1_000_000_000_000
	MaxWalletCurrencies = 64
	// Replacing a wallet from an archive can remove and add disjoint keys.
	maxWalletDeltas = 2 * MaxWalletCurrencies
)

var (
	ErrInvalid      = errors.New("invalid wallet amounts")
	ErrBalanceLimit = errors.New("wallet balance or currency limit reached")
)

// WalletAmounts maps currency keys to integer amounts. A missing balance
// means zero. Changesets can carry negative amounts.
type WalletAmounts map[string]int64

type WalletChange struct {
	CharacterID string `json:"character_id"`
	Currency    string `json:"currency"`
	Previous    int64  `json:"previous"`
	Current     int64  `json:"current"`
}

type ItemStack struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
}

func ValidCurrency(key string) bool { return keys.Valid(key, 64) }

type assetReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadWallet(ctx context.Context, query assetReader, character string) (WalletAmounts, error) {
	rows, err := query.QueryContext(ctx, `SELECT currency_key, balance FROM wallets WHERE character_id = $1`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	balances := make(WalletAmounts)
	for rows.Next() {
		var currency string
		var balance int64
		if err := rows.Scan(&currency, &balance); err != nil {
			return nil, err
		}
		balances[currency] = balance
	}
	return balances, rows.Err()
}

// ApplyWallet updates a locked character's currency balances and ledger.
func ApplyWallet(ctx context.Context, tx *sql.Tx, character, primaryCurrency, source, receipt string,
	deltas WalletAmounts) ([]WalletChange, error) {
	return applyLedgerChange(ctx, tx, character, primaryCurrency, source, receipt, deltas, ItemStack{})
}

// CreditReward adds the wallet and inventory components of one award and
// writes a single ledger entry. The caller locks the character and owns the
// transaction, including the reward receipt and rollback on any error.
func CreditReward(ctx context.Context, tx *sql.Tx, character, primaryCurrency, source, receipt string,
	credits WalletAmounts, item ItemStack) error {
	if len(credits) == 0 {
		return CreditItem(ctx, tx, character, source, receipt, item)
	}
	if item.Quantity < 0 || item.Quantity == 0 && item.Key != "" || item.Quantity > 0 && !keys.Valid(item.Key, 64) {
		return ErrInvalid
	}
	for _, delta := range credits {
		if delta <= 0 {
			return ErrInvalid
		}
	}
	if item.Quantity > 0 {
		if err := addItem(ctx, tx, character, item); err != nil {
			return err
		}
	}
	_, err := applyLedgerChange(ctx, tx, character, primaryCurrency, source, receipt, credits, item)
	return err
}

// applyLedgerChange assumes the enclosing asset operation has applied the
// corresponding inventory change. One wallet slot is reserved for primaryCurrency.
func applyLedgerChange(ctx context.Context, tx *sql.Tx, character, primaryCurrency, source, receipt string,
	deltas WalletAmounts, item ItemStack) ([]WalletChange, error) {
	if len(deltas) == 0 {
		return nil, recordItemChange(ctx, tx, character, source, receipt, item)
	}
	if len(deltas) > maxWalletDeltas {
		return nil, ErrInvalid
	}
	balances, err := ReadWallet(ctx, tx, character)
	if err != nil {
		return nil, err
	}
	funded := len(balances)
	if balances[primaryCurrency] > 0 {
		funded--
	}
	updated := make(WalletAmounts, len(deltas))
	changes := make([]WalletChange, 0, len(deltas))
	for _, currency := range slices.Sorted(maps.Keys(deltas)) {
		delta := deltas[currency]
		if !ValidCurrency(currency) || delta == 0 || delta < -MaxWalletBalance || delta > MaxWalletBalance {
			return nil, ErrInvalid
		}
		before := balances[currency]
		after := before + delta
		if after < 0 || after > MaxWalletBalance {
			return nil, ErrBalanceLimit
		}
		if currency != primaryCurrency {
			switch {
			case before == 0:
				funded++
			case after == 0:
				funded--
			}
		}
		updated[currency] = after
		changes = append(changes, WalletChange{CharacterID: character, Currency: currency, Previous: before, Current: after})
	}
	if funded >= MaxWalletCurrencies {
		return nil, ErrBalanceLimit
	}
	if err := writeWalletBalances(ctx, tx, character, updated); err != nil {
		return nil, err
	}
	if err := recordChange(ctx, tx, character, source, receipt, deltas, item); err != nil {
		return nil, err
	}
	return changes, nil
}

// Write absolute values after validating the final wallet. Zero removes a row.
// The caller holds the character lock and supplies only the keys being changed.
func writeWalletBalances(ctx context.Context, tx *sql.Tx, character string, balances WalletAmounts) error {
	removed := make([]string, 0)
	keys := make([]string, 0, len(balances))
	values := make([]int64, 0, len(balances))
	for currency, balance := range balances {
		if !ValidCurrency(currency) || balance < 0 || balance > MaxWalletBalance {
			return ErrInvalid
		}
		if balance == 0 {
			removed = append(removed, currency)
			continue
		}
		keys, values = append(keys, currency), append(values, balance)
	}
	if len(removed) > 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM wallets WHERE character_id = $1 AND currency_key = ANY($2::varchar[])`,
			character, removed); err != nil {
			return err
		}
	}
	if len(keys) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO wallets (character_id, currency_key, balance)
		SELECT $1, entry.currency_key, entry.balance FROM unnest($2::varchar[], $3::bigint[]) AS entry(currency_key, balance)
		ON CONFLICT (character_id, currency_key) DO UPDATE SET balance = EXCLUDED.balance`, character, keys, values)
	return err
}
