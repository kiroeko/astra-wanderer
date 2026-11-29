package updates

import (
	"context"
	"database/sql"
)

// ScrubCombinedUpdateReceiptsTx removes departed players' results while
// keeping the other results and the key that makes the operation idempotent.
func ScrubCombinedUpdateReceiptsTx(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	_, err := tx.ExecContext(ctx, `WITH targets AS (
			SELECT request_key FROM multi_update_receipts
			WHERE (response_data#>'{result,writes}') @> jsonb_build_array(jsonb_build_object('owner_id', $1::text))
			UNION
			SELECT r.request_key FROM unnest($2::varchar[]) AS character(id) JOIN multi_update_receipts r
			ON (r.response_data#>'{result,wallets}') @> jsonb_build_array(jsonb_build_object('character_id', character.id))
		) UPDATE multi_update_receipts r SET response_data = jsonb_set(jsonb_set(r.response_data, '{result,writes}', (
			SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.response_data#>'{result,writes}') = 'array'
			THEN r.response_data#>'{result,writes}' ELSE '[]'::jsonb END) WITH ORDINALITY AS writes(item, ord)
			WHERE item->>'owner_id' IS DISTINCT FROM $1)), '{result,wallets}', (
			SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.response_data#>'{result,wallets}') = 'array'
			THEN r.response_data#>'{result,wallets}' ELSE '[]'::jsonb END) WITH ORDINALITY AS wallets(item, ord)
			WHERE NOT COALESCE(item->>'character_id' = ANY($2::varchar[]), FALSE)))
			FROM targets WHERE targets.request_key = r.request_key`, account, characters)
	return err
}
