package assets

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

// RecordItemChange writes a ledger entry in the transaction which updates inventory.
func RecordItemChange(ctx context.Context, tx *sql.Tx, character, source, receipt string, item ItemStack) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, $2, $3, 0, $4, $5)`, character, source, receipt, item.Key, item.Quantity)
	return err
}

func recordChange(ctx context.Context, tx *sql.Tx, character, source, receipt string, currencies WalletAmounts, item ItemStack) error {
	keys := slices.Sorted(maps.Keys(currencies))
	deltas := make([]int64, 0, len(keys))
	for _, key := range keys {
		deltas = append(deltas, currencies[key])
	}
	_, err := tx.ExecContext(ctx, `WITH event AS (
		INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
		VALUES ($1, $2, $3, $4, $5, $6) RETURNING id
	) INSERT INTO asset_ledger_wallet_deltas (ledger_id, currency_key, delta)
	SELECT event.id, line.currency_key, line.delta FROM event
	CROSS JOIN unnest($7::varchar[], $8::bigint[]) AS line(currency_key, delta)`,
		character, source, receipt, len(keys), item.Key, item.Quantity, keys, deltas)
	return err
}
