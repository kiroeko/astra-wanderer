package backend

import (
	"context"
	"database/sql"
)

// Check receipts that retain independent amounts. Check from receipts to the
// ledger because a counterparty's removal can leave valid historical entries.
func readAssetReceiptIssues(ctx context.Context, tx *sql.Tx, character string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `WITH evidence(issue, source, receipt, gold, item, quantity) AS (
		SELECT 'grant_evidence', 'grant', id, gold, item_key, quantity
			FROM operator_grants WHERE character_id = $1
		UNION ALL
		SELECT 'room_reward_evidence', '', result_id, gold, item_key, quantity
			FROM room_reward_receipts WHERE character_id = $1
		UNION ALL
		SELECT 'purchase_evidence', 'purchase', provider_key || '/' || order_id, gold, item_key, quantity
			FROM platform_purchases WHERE character_id = $1
		UNION ALL
		SELECT 'trade_evidence', 'trade', id, price, item_key, -quantity
			FROM trade_offers WHERE seller_id = $1 AND status = 'accepted'
		UNION ALL
		SELECT 'trade_evidence', 'trade', id, -price, item_key, quantity
			FROM trade_offers WHERE buyer_id = $1 AND status = 'accepted'
		UNION ALL
		SELECT 'tournament_evidence', 'tournament', id, reward_gold, reward_item, reward_qty
			FROM tournaments WHERE winner_id = $1 AND settled_at IS NOT NULL
	)
	SELECT DISTINCT e.issue FROM evidence e
	LEFT JOIN asset_ledger l ON l.character_id = $1 AND l.receipt_id = e.receipt
		AND (e.source = '' OR l.source = e.source)
		AND l.gold_delta = e.gold AND l.item_key = e.item AND l.item_delta = e.quantity
	WHERE l.id IS NULL ORDER BY e.issue`, character)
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
