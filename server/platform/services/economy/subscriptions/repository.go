package subscriptions

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

var (
	ErrInvalid          = errors.New("invalid request")
	ErrConflict         = errors.New("record already exists or has changed")
	ErrForbidden        = errors.New("permission denied")
	ErrNotFound         = errors.New("record not found")
	ErrOwnerUnavailable = errors.New("no linked subscription owner")
	ErrPlanUnavailable  = errors.New("no configured subscription plan")
)

func transact(ctx context.Context, db *sql.DB, operation func(*sql.Tx) (View, error)) (View, error) {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return View{}, err
	}
	defer tx.Rollback()
	result, err := operation(tx)
	if err != nil {
		return View{}, err
	}
	if err := tx.Commit(); err != nil {
		return View{}, err
	}
	return result, nil
}

type rowQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Billing status and access are projected separately. A canceled agreement
// keeps access through its last paid interval. Refunded intervals have no
// access, even if an older delivery is replayed after the refund.
const viewColumns = `s.provider_key, s.subscription_id, s.account_id, s.product_key, s.currency, s.amount::text,
	s.entitlement, effective.status, s.billing_status, effective.entitled, p.period_start, p.period_end,
	s.updated_at, s.created_at`

const viewTables = ` FROM platform_subscriptions s
	LEFT JOIN LATERAL (
		SELECT period_start, period_end, state FROM platform_subscription_payments p
		WHERE p.provider_key = s.provider_key AND p.subscription_id = s.subscription_id
			AND p.period_start <= statement_timestamp()
		ORDER BY (p.state = 'paid' AND p.period_end > statement_timestamp()) DESC,
			p.period_start DESC, p.period_end DESC, p.transaction_id DESC
		LIMIT 1
	) p ON TRUE
	CROSS JOIN LATERAL (
		SELECT s.account_id <> '' AND COALESCE(p.state = 'paid' AND p.period_end > statement_timestamp(), false) AS entitled
	) access
	CROSS JOIN LATERAL (
		SELECT CASE
			WHEN p.state IN ('refund', 'chargeback') THEN 'revoked'
			WHEN s.billing_status = 'canceled' THEN 'canceled'
			WHEN access.entitled THEN 'active'
			WHEN p.state = 'paid' THEN 'expired'
			ELSE 'pending'
		END AS status, access.entitled
	) effective`

type fieldScanner interface{ Scan(...any) error }

func scanView(row fieldScanner) (View, error) {
	var view View
	err := row.Scan(&view.Provider, &view.SubscriptionID, &view.AccountID, &view.Product, &view.Currency, &view.Amount,
		&view.Entitlement, &view.Status, &view.BillingStatus, &view.Entitled, &view.CurrentPeriodStart, &view.CurrentPeriodEnd,
		&view.UpdatedAt, &view.CreatedAt)
	return view, err
}

func Read(ctx context.Context, db rowQuery, provider, id string) (View, error) {
	return scanView(db.QueryRowContext(ctx, `SELECT `+viewColumns+viewTables+`
		WHERE s.provider_key = $1 AND s.subscription_id = $2`, provider, id))
}

type Filter struct {
	Provider string
	Account  string
	Status   State
}

type Position struct {
	CreatedAt              time.Time
	Provider, Subscription string
}

func List(ctx context.Context, db *sql.DB, filter Filter, after Position, limit int) ([]View, bool, error) {
	query := `SELECT ` + viewColumns + viewTables + ` WHERE TRUE`
	args := make([]any, 0, 7)
	bind := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	if filter.Provider != "" {
		query += " AND s.provider_key = " + bind(filter.Provider)
	}
	if filter.Account != "" {
		query += " AND s.account_id = " + bind(filter.Account)
	}
	if filter.Status != "" {
		query += " AND effective.status = " + bind(filter.Status)
	}
	if after.Provider != "" {
		query += ` AND (s.created_at, s.provider_key, s.subscription_id) < (` +
			bind(after.CreatedAt) + ", " + bind(after.Provider) + ", " + bind(after.Subscription) + ")"
	}
	query += " ORDER BY s.created_at DESC, s.provider_key DESC, s.subscription_id DESC LIMIT " + bind(limit+1)
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	result := make([]View, 0, limit)
	for rows.Next() {
		if len(result) == limit {
			return result, true, nil
		}
		entry, err := scanView(rows)
		if err != nil {
			return nil, false, err
		}
		result = append(result, entry)
	}
	return result, false, rows.Err()
}

func RecentPayments(ctx context.Context, db *sql.DB, provider, id string, limit int) ([]Payment, error) {
	rows, err := db.QueryContext(ctx, `SELECT transaction_id, state, period_start, period_end, updated_at
		FROM platform_subscription_payments WHERE provider_key = $1 AND subscription_id = $2
		ORDER BY period_start DESC, period_end DESC, transaction_id DESC LIMIT $3`, provider, id, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Payment, 0, limit)
	for rows.Next() {
		var p Payment
		if err := rows.Scan(&p.TransactionID, &p.State, &p.PeriodStart, &p.PeriodEnd, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func AccountHasAccess(ctx context.Context, db rowQuery, account, entitlement string) (bool, error) {
	if !keys.Valid(account, 64) || !keys.Valid(entitlement, 64) {
		return false, ErrInvalid
	}
	var allowed bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM platform_subscriptions s
		JOIN accounts a ON a.id = s.account_id AND a.deletion_requested_at IS NULL
		JOIN platform_subscription_payments p USING (provider_key, subscription_id)
		WHERE s.account_id = $1 AND s.entitlement = $2 AND p.state = 'paid'
			AND p.period_start <= statement_timestamp() AND statement_timestamp() < p.period_end
	)`, account, entitlement).Scan(&allowed)
	return allowed, err
}

// RetainedPlan returns the terms retained with an established
// agreement so historical settlement evidence stays checkable after a catalog edit.
func RetainedPlan(ctx context.Context, db rowQuery, provider, subscriptionID string) (string, Plan, error) {
	if !keys.Valid(provider, 24) || !keys.Valid(subscriptionID, 64) {
		return "", Plan{}, ErrInvalid
	}
	var product string
	var plan Plan
	err := db.QueryRowContext(ctx, `SELECT product_key, currency, amount, entitlement, period_unit, period_count
		FROM platform_subscriptions WHERE provider_key = $1 AND subscription_id = $2`, provider, subscriptionID).
		Scan(&product, &plan.Currency, &plan.Amount, &plan.Entitlement, &plan.Period, &plan.Frequency)
	if errors.Is(err, sql.ErrNoRows) {
		return "", Plan{}, ErrNotFound
	}
	return product, plan, err
}
