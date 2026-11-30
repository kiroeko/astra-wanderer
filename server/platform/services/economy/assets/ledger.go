package assets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

func validReceipt(source, receipt string) bool {
	return validLedgerKey(source, 16) && validLedgerKey(receipt, 160)
}

func validLedgerKey(value string, maximum int) bool {
	if len(value) == 0 || len(value) > maximum {
		return false
	}
	for _, ch := range value {
		if ch == 0 || ch > 127 {
			return false
		}
	}
	return true
}

func (w Writer) replayed(ctx context.Context, source, receipt string, deltas WalletAmounts, item ItemStack) (bool, error) {
	var stored ItemStack
	var encoded []byte
	err := w.tx.QueryRowContext(ctx, `SELECT l.item_key, l.item_delta,
		COALESCE((SELECT jsonb_object_agg(d.currency_key, d.delta) FROM asset_ledger_wallet_deltas d WHERE d.ledger_id = l.id), '{}')
		FROM asset_ledger l WHERE l.character_id = $1 AND l.source = $2 AND l.receipt_id = $3`,
		w.character, source, receipt).Scan(&stored.Key, &stored.Quantity, &encoded)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var previous WalletAmounts
	if err := json.Unmarshal(encoded, &previous); err != nil {
		return false, err
	}
	if stored != item || !maps.Equal(previous, deltas) {
		return false, ErrReceiptConflict
	}
	return true, nil
}

func recordItemChange(ctx context.Context, tx *sql.Tx, character, source, receipt string, item ItemStack) error {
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
