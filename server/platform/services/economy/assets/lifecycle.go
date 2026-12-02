package assets

import (
	"context"
	"database/sql"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// RestoreHoldings replaces archived holdings and records the net changes.
// The import use case owns the archive receipt and checks retries first.
func (w Writer) RestoreHoldings(ctx context.Context, primaryCurrency, source, receipt string, wanted WalletAmounts, items map[string]int64) error {
	if w.tx == nil || !validReceipt(source, receipt+"/wallet") {
		return ErrInvalid
	}
	if w.shared {
		if len(wanted)+len(items) > 0 {
			return ErrInvalid
		}
		return nil // Managed backpack contents are restored by the game's save operation.
	}
	for key, quantity := range items {
		if !keys.Valid(key, 64) || !validReceipt(source, receipt+"/item/"+key) || quantity < 0 || quantity > MaxWalletBalance {
			return ErrInvalid
		}
	}
	for currency, balance := range wanted {
		if !ValidCurrency(currency) || balance <= 0 || balance > MaxWalletBalance {
			return ErrInvalid
		}
	}
	previous, err := ReadWallet(ctx, w.tx, w.character)
	if err != nil {
		return err
	}
	deltas := make(WalletAmounts, len(previous)+len(wanted))
	for currency, balance := range previous {
		if balance > MaxWalletBalance {
			return ErrBalanceLimit
		}
		if delta := wanted[currency] - int64(balance); delta != 0 {
			deltas[currency] = delta
		}
	}
	for currency, balance := range wanted {
		if previous[currency] == 0 {
			deltas[currency] = balance
		}
	}
	if len(deltas) > 0 {
		if _, err := w.AdjustWallet(ctx, primaryCurrency, source, receipt+"/wallet", deltas); err != nil {
			return err
		}
	}
	return w.replaceItems(ctx, source, receipt, items, nil)
}

func (w Writer) replaceItems(ctx context.Context, source, receipt string, items map[string]int64, categories map[string]Category) error {
	keys := slices.Sorted(maps.Keys(items))
	quantities := make([]int64, len(keys))
	kinds := make([]string, len(keys))
	for index, key := range keys {
		quantities[index] = items[key]
		kind := categories[key]
		if kind == "" {
			kind = Material
		}
		kinds[index] = string(kind)
	}
	_, err := w.tx.ExecContext(ctx, `WITH wanted AS (
		SELECT item_key, quantity, category FROM unnest($4::varchar[], $5::bigint[],$6::varchar[]) AS archive(item_key, quantity,category)
		WHERE quantity > 0
	), before AS MATERIALIZED (
		SELECT item_key, quantity FROM item_stacks WHERE character_id = $1
	), removed AS (
		DELETE FROM item_stacks AS stock WHERE character_id = $1
		AND NOT EXISTS (SELECT 1 FROM wanted WHERE wanted.item_key = stock.item_key)
	), restored AS (
		INSERT INTO item_stacks (character_id, item_key, quantity,category)
		SELECT $1, wanted.item_key, wanted.quantity,wanted.category FROM wanted LEFT JOIN before USING (item_key)
		WHERE before.quantity IS DISTINCT FROM wanted.quantity
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = EXCLUDED.quantity,category=EXCLUDED.category
	)
	INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
	SELECT $1, $2, $3 || '/item/' || item_key, 0, item_key,
		COALESCE(wanted.quantity, 0) - COALESCE(before.quantity, 0)
	FROM before FULL JOIN wanted USING (item_key)
	WHERE COALESCE(wanted.quantity, 0) <> COALESCE(before.quantity, 0)
	ORDER BY item_key`, w.character, source, receipt, keys, quantities, kinds)
	return err
}

// PurgeCharactersTx removes both holdings and asset history in the account
// retirement transaction. Ledger lines and annotations follow their entries.
func PurgeCharactersTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	for _, query := range []string{
		`DELETE FROM asset_mail WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM asset_deliveries WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM asset_equipment WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM wallets WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM item_stacks WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM operator_grants WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM asset_ledger WHERE character_id = ANY($1::varchar[])`,
	} {
		if _, err := tx.ExecContext(ctx, query, characters); err != nil {
			return err
		}
	}
	return nil
}
