package backend

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

const (
	GoldCurrency        = "gold"
	maxWalletBalance    = 1_000_000_000_000
	maxWalletCurrencies = 64
	// Replacing a wallet from an archive can remove and add disjoint keys.
	maxWalletDeltas = 2 * maxWalletCurrencies
)

// WalletAmounts is a map of currency keys to integer amounts. A missing
// balance means zero. Changesets can carry negative amounts.
type WalletAmounts map[string]int64

type WalletChange struct {
	CharacterID string `json:"character_id"`
	Currency    string `json:"currency"`
	Previous    int64  `json:"previous"`
	Current     int64  `json:"current"`
}

func validCurrencyKey(key string) bool { return ValidKey(key, 64) }

func goldWalletDelta(amount int64) WalletAmounts {
	if amount == 0 {
		return nil
	}
	return WalletAmounts{GoldCurrency: amount}
}

func readWallet(ctx context.Context, query economyReader, character string) (WalletAmounts, error) {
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

// Apply the complete changeset to the locked character and append its ledger
// event in the same transaction. The item in the event is applied by the
// caller, which can enforce its own transfer or inventory rules.
func applyWalletAndRecord(ctx context.Context, tx *sql.Tx, character, source, receipt string,
	deltas WalletAmounts, item ItemStack) ([]WalletChange, error) {
	if len(deltas) == 0 {
		return nil, recordAssetChange(ctx, tx, character, source, receipt, nil, item)
	}
	if len(deltas) > maxWalletDeltas {
		return nil, ErrInvalid
	}
	balances, err := readWallet(ctx, tx, character)
	if err != nil {
		return nil, err
	}
	funded := len(balances)
	if balances[GoldCurrency] > 0 {
		funded--
	}
	updated := make(WalletAmounts, len(deltas))
	changes := make([]WalletChange, 0, len(deltas))
	for _, currency := range slices.Sorted(maps.Keys(deltas)) {
		delta := deltas[currency]
		if !validCurrencyKey(currency) || delta == 0 || delta < -maxWalletBalance || delta > maxWalletBalance {
			return nil, ErrInvalid
		}
		before := balances[currency]
		after := before + delta
		if after < 0 || after > maxWalletBalance {
			return nil, ErrConflict
		}
		if currency != GoldCurrency {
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
	if funded >= maxWalletCurrencies {
		return nil, ErrConflict
	}
	if err := writeWalletBalances(ctx, tx, character, updated); err != nil {
		return nil, err
	}
	if err := recordAssetChange(ctx, tx, character, source, receipt, deltas, item); err != nil {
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
		if !validCurrencyKey(currency) || balance < 0 || balance > maxWalletBalance {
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

func setWalletBalance(ctx context.Context, tx *sql.Tx, character, currency string, amount int64) error {
	return writeWalletBalances(ctx, tx, character, WalletAmounts{currency: amount})
}
