// Package assets stores wallet balances and immutable asset ledger entries.
package assets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"slices"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

const (
	GoldCurrency        = "gold"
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

// WalletBalances uses decimal JSON strings so every digit survives a browser round trip.
type WalletBalances map[string]uint64

func (balances WalletBalances) MarshalJSON() ([]byte, error) {
	return json.Marshal(balanceStrings(balances))
}

func (balances *WalletBalances) UnmarshalJSON(raw []byte) error {
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	result := make(WalletBalances, len(values))
	for key, value := range values {
		amount, err := strconv.ParseUint(value, 10, 64)
		if err != nil {
			return err
		}
		result[key] = amount
	}
	*balances = result
	return nil
}

func balanceStrings(balances WalletBalances) map[string]string {
	result := make(map[string]string, len(balances))
	for key, value := range balances {
		result[key] = strconv.FormatUint(value, 10)
	}
	return result
}

type WalletChange struct {
	CharacterID string `json:"character_id"`
	Currency    string `json:"currency"`
	Previous    uint64 `json:"previous,string"`
	Current     uint64 `json:"current,string"`
}

type ItemStack struct {
	Key      string `json:"key"`
	Quantity int64  `json:"quantity"`
}

func ValidCurrency(key string) bool { return keys.Valid(key, 64) }

type assetReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func ReadWallet(ctx context.Context, query assetReader, character string) (WalletBalances, error) {
	rows, err := query.QueryContext(ctx, `SELECT currency_key, balance::text FROM wallets WHERE character_id = $1`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	balances := make(WalletBalances)
	for rows.Next() {
		var currency string
		var balance uint64
		if err := rows.Scan(&currency, &balance); err != nil {
			return nil, err
		}
		balances[currency] = balance
	}
	return balances, rows.Err()
}

// AdjustWallet applies a signed wallet change. A composed operation owns the
// receipt that stores the returned before and after balances for exact replay.
func (w Writer) AdjustWallet(ctx context.Context, primaryCurrency, source, receipt string,
	deltas WalletAmounts) ([]WalletChange, error) {
	if w.tx == nil || len(deltas) == 0 || !validReceipt(source, receipt) {
		return nil, ErrInvalid
	}
	if previous, err := w.replayed(ctx, source, receipt, deltas, ItemStack{}); err != nil || previous {
		if err == nil {
			err = ErrReceiptConflict
		}
		return nil, err
	}
	plan, err := w.planWallet(ctx, primaryCurrency, deltas)
	if err != nil {
		return nil, err
	}
	if err := w.commitChange(ctx, plan, source, receipt, deltas, ItemStack{}); err != nil {
		return nil, err
	}
	return plan.changes, nil
}

type walletPlan struct {
	updated WalletBalances
	changes []WalletChange
}

// Evaluate all wallet limits before writing holdings or receipts. One slot
// is reserved for primaryCurrency.
func (w Writer) planWallet(ctx context.Context, primaryCurrency string, deltas WalletAmounts) (walletPlan, error) {
	if len(deltas) == 0 {
		return walletPlan{}, nil
	}
	if !ValidCurrency(primaryCurrency) || len(deltas) > maxWalletDeltas {
		return walletPlan{}, ErrInvalid
	}
	balances, err := ReadWallet(ctx, w.tx, w.character)
	if err != nil {
		return walletPlan{}, err
	}
	funded := len(balances)
	if balances[primaryCurrency] > 0 {
		funded--
	}
	updated := make(WalletBalances, len(deltas))
	changes := make([]WalletChange, 0, len(deltas))
	for _, currency := range slices.Sorted(maps.Keys(deltas)) {
		delta := deltas[currency]
		if !ValidCurrency(currency) || delta == 0 || delta < -MaxWalletBalance || delta > MaxWalletBalance {
			return walletPlan{}, ErrInvalid
		}
		before := balances[currency]
		after, fits := applyWalletDelta(before, delta, w.walletLimit())
		if !fits {
			return walletPlan{}, ErrBalanceLimit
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
		changes = append(changes, WalletChange{CharacterID: w.character, Currency: currency, Previous: before, Current: after})
	}
	if !w.shared && funded >= MaxWalletCurrencies {
		return walletPlan{}, ErrBalanceLimit
	}
	return walletPlan{updated: updated, changes: changes}, nil
}

func (w Writer) walletLimit() uint64 {
	if w.shared {
		return math.MaxUint64
	}
	return MaxWalletBalance
}

func applyWalletDelta(before uint64, delta int64, limit uint64) (uint64, bool) {
	if delta >= 0 {
		if before > limit || uint64(delta) > limit-before {
			return 0, false
		}
		return before + uint64(delta), true
	}
	amount := uint64(-(delta + 1)) + 1
	if amount > before {
		return 0, false
	}
	after := before - amount
	return after, after <= limit
}

func (w Writer) commitChange(ctx context.Context, plan walletPlan, source, receipt string, deltas WalletAmounts, item ItemStack) error {
	if len(deltas) == 0 {
		return recordItemChange(ctx, w.tx, w.character, source, receipt, item)
	}
	if err := writeWalletBalances(ctx, w.tx, w.character, plan.updated); err != nil {
		return err
	}
	return recordChange(ctx, w.tx, w.character, source, receipt, deltas, item)
}

// Write absolute values after validating the final wallet. Zero removes a row.
// The caller holds the character lock and supplies only the keys being changed.
func writeWalletBalances(ctx context.Context, tx *sql.Tx, character string, balances WalletBalances) error {
	removed := make([]string, 0)
	keys := make([]string, 0, len(balances))
	values := make([]string, 0, len(balances))
	for currency, balance := range balances {
		if !ValidCurrency(currency) {
			return ErrInvalid
		}
		if balance == 0 {
			removed = append(removed, currency)
			continue
		}
		keys, values = append(keys, currency), append(values, strconv.FormatUint(balance, 10))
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
		SELECT $1, entry.currency_key, entry.balance::numeric FROM unnest($2::varchar[], $3::text[]) AS entry(currency_key, balance)
		ON CONFLICT (character_id, currency_key) DO UPDATE SET balance = EXCLUDED.balance`, character, keys, values)
	return err
}
