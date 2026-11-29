package commerce

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type ReportSource struct {
	Provider      string     `json:"provider"`
	Stream        string     `json:"stream"`
	CursorAt      time.Time  `json:"cursor_at"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	Pending       int64      `json:"pending"`
	Issues        int64      `json:"issues"`
}

type ReportIssue struct {
	ID             string    `json:"id"`
	Provider       string    `json:"provider"`
	Stream         string    `json:"stream"`
	TransactionID  string    `json:"transaction_id"`
	OrderID        string    `json:"order_id"`
	SubscriptionID string    `json:"subscription_id"`
	SourceStatus   string    `json:"source_status"`
	Outcome        string    `json:"outcome"`
	Status         string    `json:"status"`
	FirstSeenAt    time.Time `json:"first_seen_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	Attempts       int       `json:"attempts"`
}

type ReportRetry struct {
	ID     string `json:"id"`
	Queued bool   `json:"queued"`
}

type ReportIssues struct {
	Issues []ReportIssue `json:"issues"`
	Next   string        `json:"next_after"`
}

func (s *Reports) Sources(ctx context.Context) ([]ReportSource, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.provider_key,s.cursor_at,s.last_checked_at,s.last_success_at,s.last_error,
		(SELECT count(*) FROM platform_report_entries e WHERE e.provider_key=s.provider_key AND state='pending'),
		(SELECT count(*) FROM platform_report_entries e WHERE e.provider_key=s.provider_key AND state='open')
		FROM platform_report_sources s ORDER BY s.provider_key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sources := make([]ReportSource, 0)
	for rows.Next() {
		source := ReportSource{Stream: "settlement"}
		if err := rows.Scan(&source.Provider, &source.CursorAt, &source.LastCheckedAt, &source.LastSuccessAt, &source.LastError, &source.Pending, &source.Issues); err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	return sources, rows.Err()
}

func (s *Reports) Issues(ctx context.Context, provider, state string, after int64, limit int) (ReportIssues, error) {
	if limit < 1 || limit > 100 || after < 0 {
		return ReportIssues{}, postgres.ErrInvalid
	}
	if provider != "" && !keys.Valid(provider, 24) || state != "" && state != "open" && state != "resolved" {
		return ReportIssues{}, postgres.ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id,provider_key,transaction_id,order_id,subscription_id,source_status,
			outcome,state,first_seen_at,updated_at,attempts FROM platform_report_entries WHERE was_issue AND state <> 'pending'
			AND ($1='' OR provider_key=$1) AND ($2='' OR state=$2) AND ($3=0 OR id<$3)
			ORDER BY id DESC LIMIT $4`, provider, state, after, limit+1)
	if err != nil {
		return ReportIssues{}, err
	}
	defer rows.Close()
	issues := make([]ReportIssue, 0, limit)
	next := ""
	for rows.Next() {
		if len(issues) == limit {
			next = issues[len(issues)-1].ID
			break
		}
		issue := ReportIssue{Stream: "settlement"}
		if err := rows.Scan(&issue.ID, &issue.Provider, &issue.TransactionID, &issue.OrderID, &issue.SubscriptionID, &issue.SourceStatus,
			&issue.Outcome, &issue.Status, &issue.FirstSeenAt, &issue.UpdatedAt, &issue.Attempts); err != nil {
			return ReportIssues{}, err
		}
		issues = append(issues, issue)
	}
	return ReportIssues{Issues: issues, Next: next}, rows.Err()
}

func (s *Reports) Retry(ctx context.Context, actor identity.Identity, access [32]byte,
	id int64, request, reason string, configured func(provider string) bool) (ReportRetry, error) {
	if id < 1 || configured == nil {
		return ReportRetry{}, postgres.ErrInvalid
	}
	raw := strconv.FormatInt(id, 10)
	return staff.RecordChangeWithFingerprint(ctx, s.db, actor, ReconcilePermission, request,
		"retry_platform_reconciliation", raw, reason, nil, nil, nil, func(tx *sql.Tx) (ReportRetry, error) {
			var provider, state string
			err := tx.QueryRowContext(ctx, `SELECT provider_key,state FROM platform_report_entries
				WHERE id=$1 AND was_issue FOR UPDATE`, id).Scan(&provider, &state)
			if postgres.IsMissing(err) {
				return ReportRetry{}, postgres.ErrNotFound
			}
			if err != nil {
				return ReportRetry{}, err
			}
			if state != "open" {
				return ReportRetry{}, postgres.ErrConflict
			}
			if !configured(provider) {
				return ReportRetry{}, ErrUnavailable
			}
			_, err = tx.ExecContext(ctx, `UPDATE platform_report_entries SET retry_at=statement_timestamp() WHERE id=$1`, id)
			return ReportRetry{ID: raw, Queued: err == nil}, err
		}, func(tx *sql.Tx) error {
			if err := staff.RequireTx(ctx, tx, actor, "purchases.read"); err != nil {
				return err
			}
			return identity.LockAccessSession(ctx, tx, actor, access)
		})
}
