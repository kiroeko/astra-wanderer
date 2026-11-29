package relationships

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func ExportFriendships(ctx context.Context, tx *sql.Tx, account string, budget *identity.AccountExportBudget) ([]json.RawMessage, error) {
	return budget.ReadSection(ctx, tx, account, `SELECT CASE WHEN first_id = $1 THEN second_id ELSE first_id END AS account_id,
			created_at, CASE WHEN first_id = $1 THEN first_metadata ELSE second_metadata END AS metadata
			FROM friendships WHERE first_id = $1 OR second_id = $1 ORDER BY account_id`)
}

func ExportRequests(ctx context.Context, tx *sql.Tx, account string, budget *identity.AccountExportBudget) ([]json.RawMessage, error) {
	return budget.ReadSection(ctx, tx, account, `SELECT id, sender_id, target_id, created_at FROM friend_requests
			WHERE sender_id = $1 OR target_id = $1 ORDER BY id`)
}

func ExportBlocks(ctx context.Context, tx *sql.Tx, account string, budget *identity.AccountExportBudget) ([]json.RawMessage, error) {
	return budget.ReadSection(ctx, tx, account, `SELECT target_id AS account_id, created_at FROM account_blocks
			WHERE blocker_id = $1 ORDER BY target_id`)
}
