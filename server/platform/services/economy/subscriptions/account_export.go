package subscriptions

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func ExportAgreements(ctx context.Context, tx *sql.Tx, account string, budget *identity.AccountExportBudget) ([]json.RawMessage, error) {
	return budget.ReadSection(ctx, tx, account, `SELECT provider_key, subscription_id, product_key, currency,
			amount::text AS amount, entitlement, period_unit, period_count, billing_status, billing_updated_at, created_at, updated_at
			FROM platform_subscriptions WHERE account_id = $1 ORDER BY provider_key, subscription_id`)
}

func ExportPayments(ctx context.Context, tx *sql.Tx, account string, budget *identity.AccountExportBudget) ([]json.RawMessage, error) {
	return budget.ReadSection(ctx, tx, account, `SELECT p.provider_key, p.subscription_id, p.transaction_id,
			p.state, p.period_start, p.period_end, p.updated_at FROM platform_subscription_payments p
			JOIN platform_subscriptions s USING (provider_key, subscription_id)
			WHERE s.account_id = $1 ORDER BY p.provider_key, p.subscription_id, p.period_start, p.transaction_id`)
}
