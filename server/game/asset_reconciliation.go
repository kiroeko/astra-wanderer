package game

import (
	"context"
	"database/sql"
)

// CheckAssetReconciliation checks settled game receipts which still exist. A
// player's ledger can validly outlive a visitor action in a removed farm.
func CheckAssetReconciliation(ctx context.Context, tx *sql.Tx, character string) ([]string, error) {
	var missingFarm, missingLoot, missingCollection, missingEncounter, missingFurniture bool
	err := tx.QueryRowContext(ctx, `WITH recipients AS (
		SELECT id FROM characters WHERE id=$1 OR account_id=(SELECT account_id FROM asset_backpacks WHERE character_id=$1)
	) SELECT EXISTS (
		SELECT 1 FROM farm_actions f
		WHERE f.character_id IN (SELECT id FROM recipients) AND f.operation = 'harvest' AND NOT EXISTS (
			SELECT 1 FROM asset_ledger l WHERE l.character_id = $1 AND l.source = 'farm' AND l.receipt_id = f.id
				AND l.wallet_delta_count = 0 AND l.item_key = 'farm-turnip' AND l.item_delta > 0
				AND NOT EXISTS (SELECT 1 FROM asset_ledger_wallet_deltas d WHERE d.ledger_id = l.id)
		)
	), EXISTS (
		SELECT 1 FROM exploration_drops d
		WHERE d.character_id IN (SELECT id FROM recipients) AND d.claimed_at IS NOT NULL AND NOT EXISTS (
			SELECT 1 FROM asset_ledger l WHERE l.character_id = $1 AND l.source = 'loot' AND l.receipt_id = d.id
				AND l.wallet_delta_count = 0 AND l.item_key = d.item_key AND l.item_delta = d.quantity
				AND NOT EXISTS (SELECT 1 FROM asset_ledger_wallet_deltas w WHERE w.ledger_id = l.id)
		)
	), EXISTS (
		SELECT 1 FROM exploration_collection_receipts r WHERE r.character_id IN (SELECT id FROM recipients)
		AND (r.delivery IS NULL OR r.delivery ? 'items') AND NOT EXISTS (
			SELECT 1 FROM asset_ledger l WHERE l.character_id = $1 AND l.source = 'collection' AND l.receipt_id = r.id
				AND l.wallet_delta_count = 0 AND l.item_key = r.item_key
				AND l.item_delta = CASE WHEN r.delivery IS NULL THEN r.quantity ELSE (r.delivery #>> '{items,0,quantity}')::bigint END
				AND NOT EXISTS (SELECT 1 FROM asset_ledger_wallet_deltas w WHERE w.ledger_id = l.id)
		)
	), EXISTS (
		SELECT 1 FROM exploration_encounter_awards r WHERE r.character_id IN (SELECT id FROM recipients)
		AND r.delivery ? 'items' AND NOT EXISTS (
			SELECT 1 FROM asset_ledger l WHERE l.character_id = $1 AND l.source = 'encounter' AND l.receipt_id = r.id
				AND l.wallet_delta_count = 0 AND l.item_key = r.item_key AND l.item_delta = (r.delivery #>> '{items,0,quantity}')::bigint
				AND NOT EXISTS (SELECT 1 FROM asset_ledger_wallet_deltas w WHERE w.ledger_id = l.id)
		)
	), EXISTS (
		SELECT 1 FROM home_furniture_actions f WHERE f.character_id IN (SELECT id FROM recipients) AND NOT EXISTS (
			SELECT 1 FROM asset_ledger l WHERE l.character_id = $1 AND l.source = 'home_furniture' AND l.receipt_id = f.id
				AND l.wallet_delta_count = 0 AND l.item_key = f.item_key AND l.item_delta = CASE WHEN f.operation = 'place' THEN -1 ELSE 1 END
				AND NOT EXISTS (SELECT 1 FROM asset_ledger_wallet_deltas w WHERE w.ledger_id = l.id)
		)
	)`, character).Scan(&missingFarm, &missingLoot, &missingCollection, &missingEncounter, &missingFurniture)
	if err != nil {
		return nil, err
	}
	var issues []string
	if missingFarm {
		issues = append(issues, "farm_evidence")
	}
	if missingLoot {
		issues = append(issues, "loot_evidence")
	}
	if missingCollection {
		issues = append(issues, "collection_evidence")
	}
	if missingEncounter {
		issues = append(issues, "encounter_evidence")
	}
	if missingFurniture {
		issues = append(issues, "home_furniture_evidence")
	}
	return issues, nil
}
