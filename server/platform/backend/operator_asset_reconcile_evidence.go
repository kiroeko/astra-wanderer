package backend

import (
	"context"
	"database/sql"
)

// Receipt checks read through the very same transaction as the ledger totals.
func (a *API) reconciliationEvidence(ctx context.Context, tx *sql.Tx, character string) ([]string, error) {
	issues, err := readAssetReceiptIssues(ctx, tx, character)
	if err != nil || a.assetEvidence == nil {
		return issues, err
	}
	gameIssues, err := a.assetEvidence(ctx, tx, character)
	if err != nil {
		return issues, err
	}
	return append(issues, gameIssues...), nil
}

// Some domain receipts can disappear when a counterparty is erased. Check
// surviving receipts against the ledger. MultiUpdate also retains proof for
// every surviving character, so check those events in both directions.
func readAssetReceiptIssues(ctx context.Context, tx *sql.Tx, character string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH recipients AS (
		SELECT id FROM characters WHERE id=$1 OR account_id=(SELECT account_id FROM asset_backpacks WHERE character_id=$1)
	), gold_receipts(issue, source, receipt, gold, item, quantity) AS (
		SELECT 'room_reward_evidence', '', result_id, gold, item_key, quantity
			FROM room_reward_receipts WHERE character_id IN (SELECT id FROM recipients)
		UNION ALL
		SELECT 'purchase_evidence', 'purchase', provider_key || '/' || order_id, gold, item_key, quantity
			FROM platform_purchases WHERE character_id IN (SELECT id FROM recipients)
		UNION ALL
		SELECT 'trade_evidence', 'trade', id, price, item_key, -quantity
			FROM trade_offers WHERE seller_id IN (SELECT id FROM recipients) AND status = 'accepted'
		UNION ALL
		SELECT 'trade_evidence', 'trade', id, -price, item_key, quantity
			FROM trade_offers WHERE buyer_id IN (SELECT id FROM recipients) AND status = 'accepted'
		UNION ALL
		SELECT 'tournament_evidence', 'tournament', id, reward_gold, reward_item, reward_qty
			FROM tournaments WHERE winner_id IN (SELECT id FROM recipients) AND settled_at IS NOT NULL
	), wallet_receipt_rows AS (
		SELECT r.request_key,
			CASE WHEN jsonb_typeof(w.value->'currency') = 'string' THEN w.value->>'currency' END AS currency,
			CASE WHEN jsonb_typeof(w.value->'previous') = 'string' AND w.value->>'previous' ~ '^[0-9]{1,20}$'
				THEN (w.value->>'previous')::numeric END AS previous_balance,
			CASE WHEN jsonb_typeof(w.value->'current') = 'string' AND w.value->>'current' ~ '^[0-9]{1,20}$'
				THEN (w.value->>'current')::numeric END AS current_balance
		FROM multi_update_receipts r
		CROSS JOIN LATERAL jsonb_array_elements(CASE
			WHEN jsonb_typeof(r.response_data #> '{result,wallets}') = 'array'
			THEN r.response_data #> '{result,wallets}' ELSE '[]'::jsonb END) w(value)
		WHERE (r.response_data #> '{result,wallets}') @> jsonb_build_array(jsonb_build_object('character_id', $1::text))
			AND w.value->>'character_id' = $1
	), wallet_receipt_deltas AS (
		SELECT request_key, currency, CASE WHEN previous_balance BETWEEN 0 AND 18446744073709551615
			AND current_balance BETWEEN 0 AND 18446744073709551615
			AND previous_balance = trunc(previous_balance) AND current_balance = trunc(current_balance)
			AND previous_balance <> current_balance THEN current_balance - previous_balance END AS delta
		FROM wallet_receipt_rows
	), evidence(issue, source, receipt, deltas, item, quantity) AS (
		SELECT issue, source, receipt, CASE WHEN gold = 0 THEN '{}'::jsonb ELSE jsonb_build_object($2::text, gold) END,
			item, quantity FROM gold_receipts
		UNION ALL
		SELECT 'grant_evidence','grant',id,
			CASE WHEN delivery IS NULL THEN currency_deltas ELSE COALESCE((SELECT jsonb_object_agg(key,value::numeric)
				FROM jsonb_each_text(delivery->'currencies')), '{}'::jsonb) END,
			CASE WHEN delivery IS NULL THEN item_key ELSE COALESCE(delivery #>> '{items,0,key}','') END,
			CASE WHEN delivery IS NULL THEN quantity ELSE COALESCE((delivery #>> '{items,0,quantity}')::bigint,0) END
			FROM operator_grants WHERE character_id=$1 AND (delivery IS NULL OR delivery ?| ARRAY['items','currencies'])
		UNION ALL
		SELECT 'multi_update_evidence', $3::text, request_key,
			CASE WHEN COUNT(*) = COUNT(DISTINCT currency) AND COUNT(*) = COUNT(delta)
				THEN jsonb_object_agg(currency, delta) FILTER (WHERE currency IS NOT NULL) END,
			'', 0 FROM wallet_receipt_deltas GROUP BY request_key
	), matched AS MATERIALIZED (
		SELECT e.issue, l.id AS ledger_id FROM evidence e
		LEFT JOIN asset_ledger l ON l.character_id = $1 AND l.receipt_id = e.receipt
			AND (e.source = '' OR l.source = e.source)
			AND l.item_key = e.item AND l.item_delta = e.quantity
			AND e.deltas = COALESCE((SELECT jsonb_object_agg(d.currency_key, d.delta)
				FROM asset_ledger_wallet_deltas d WHERE d.ledger_id = l.id), '{}'::jsonb)
	)
	SELECT issue FROM matched WHERE ledger_id IS NULL
	UNION
	SELECT 'multi_update_evidence' FROM asset_ledger l
	WHERE l.character_id = $1 AND l.source = $3 AND NOT EXISTS (
		SELECT 1 FROM matched m WHERE m.ledger_id = l.id AND m.issue IN ('multi_update_evidence', 'room_reward_evidence')
	)
	ORDER BY issue`, character, GoldCurrency, multiUpdateSource)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	issues := make([]string, 0)
	for rows.Next() {
		var issue string
		if err := rows.Scan(&issue); err != nil {
			return nil, err
		}
		issues = append(issues, issue)
	}
	return issues, rows.Err()
}
