package assets

import (
	"context"
	"database/sql"
	"maps"
	"slices"
)

// ReplaceItemsInTx replaces a locked character's inventory and records each
// net change with a receipt derived from the caller's identifier.
func ReplaceItemsInTx(ctx context.Context, tx *sql.Tx, character, source, receipt string, items map[string]int64) error {
	keys := slices.Sorted(maps.Keys(items))
	quantities := make([]int64, len(keys))
	for index, key := range keys {
		quantities[index] = items[key]
	}
	_, err := tx.ExecContext(ctx, `WITH wanted AS (
		SELECT item_key, quantity FROM unnest($4::varchar[], $5::bigint[]) AS archive(item_key, quantity)
		WHERE quantity > 0
	), before AS MATERIALIZED (
		SELECT item_key, quantity FROM item_stacks WHERE character_id = $1
	), removed AS (
		DELETE FROM item_stacks AS stock WHERE character_id = $1
		AND NOT EXISTS (SELECT 1 FROM wanted WHERE wanted.item_key = stock.item_key)
	), restored AS (
		INSERT INTO item_stacks (character_id, item_key, quantity)
		SELECT $1, wanted.item_key, wanted.quantity FROM wanted LEFT JOIN before USING (item_key)
		WHERE before.quantity IS DISTINCT FROM wanted.quantity
		ON CONFLICT (character_id, item_key) DO UPDATE SET quantity = EXCLUDED.quantity
	)
	INSERT INTO asset_ledger (character_id, source, receipt_id, wallet_delta_count, item_key, item_delta)
	SELECT $1, $2, $3 || '/item/' || item_key, 0, item_key,
		COALESCE(wanted.quantity, 0) - COALESCE(before.quantity, 0)
	FROM before FULL JOIN wanted USING (item_key)
	WHERE COALESCE(wanted.quantity, 0) <> COALESCE(before.quantity, 0)
	ORDER BY item_key`, character, source, receipt, keys, quantities)
	return err
}

// DeleteBalancesInTx deletes wallets and item stacks for characters being purged.
func DeleteBalancesInTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM wallets WHERE character_id = ANY($1::varchar[])`, characters); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM item_stacks WHERE character_id = ANY($1::varchar[])`, characters)
	return err
}

// DeleteHistoryInTx removes asset grants and ledger entries during a purge.
func DeleteHistoryInTx(ctx context.Context, tx *sql.Tx, characters []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM operator_grants WHERE character_id = ANY($1::varchar[])`, characters); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM asset_ledger WHERE character_id = ANY($1::varchar[])`, characters)
	return err
}
