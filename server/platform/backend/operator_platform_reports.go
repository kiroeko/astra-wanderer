package backend

import (
	"database/sql"
	"net/http"
	"strconv"
	"time"
)

type operatorReportSource struct {
	Provider      string     `json:"provider"`
	Stream        string     `json:"stream"`
	CursorAt      time.Time  `json:"cursor_at"`
	LastCheckedAt *time.Time `json:"last_checked_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	Pending       int64      `json:"pending"`
	Issues        int64      `json:"issues"`
}

type operatorReportIssue struct {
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

func (a *API) registerPlatformReportRoutes() {
	const root = "/v1/admin/platform-reconciliation"
	a.operator("GET "+root, "purchases.read", a.operatorReportSources)
	a.operator("GET "+root+"/issues", "purchases.read", a.operatorReportIssues)
	a.operator("POST "+root+"/issues/{id}/retry", reconcilePlatformPurchasePermission, a.retryOperatorReportIssue)
}

func (a *API) operatorReportSources(w http.ResponseWriter, r *http.Request, _ Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	rows, err := a.store.db.QueryContext(r.Context(), `SELECT s.provider_key,s.cursor_at,s.last_checked_at,s.last_success_at,s.last_error,
		(SELECT count(*) FROM platform_report_entries e WHERE e.provider_key=s.provider_key AND state='pending'),
		(SELECT count(*) FROM platform_report_entries e WHERE e.provider_key=s.provider_key AND state='open')
		FROM platform_report_sources s ORDER BY s.provider_key`)
	if err != nil {
		return err
	}
	defer rows.Close()
	sources := make([]operatorReportSource, 0)
	for rows.Next() {
		source := operatorReportSource{Stream: "settlement"}
		if err := rows.Scan(&source.Provider, &source.CursorAt, &source.LastCheckedAt, &source.LastSuccessAt, &source.LastError, &source.Pending, &source.Issues); err != nil {
			return err
		}
		sources = append(sources, source)
	}
	return Respond(w, map[string]any{"providers": sources}, rows.Err())
}

func (a *API) operatorReportIssues(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query := r.URL.Query()
	provider, state := query.Get("provider"), query.Get("status")
	limit, after := 50, int64(0)
	var err error
	for key, values := range query {
		switch key {
		case "provider", "status", "after", "limit":
			if len(values) != 1 {
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
	}
	if raw := query.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			return ErrInvalid
		}
	}
	if raw := query.Get("after"); raw != "" {
		after, err = strconv.ParseInt(raw, 10, 64)
		if err != nil || after < 1 {
			return ErrInvalid
		}
	}
	if provider != "" && !ValidKey(provider, 24) || state != "" && state != "open" && state != "resolved" {
		return ErrInvalid
	}
	rows, err := a.store.db.QueryContext(r.Context(), `SELECT id,provider_key,transaction_id,order_id,subscription_id,source_status,
			outcome,state,first_seen_at,updated_at,attempts FROM platform_report_entries WHERE was_issue AND state <> 'pending'
			AND ($1='' OR provider_key=$1) AND ($2='' OR state=$2) AND ($3=0 OR id<$3)
			ORDER BY id DESC LIMIT $4`, provider, state, after, limit+1)
	if err != nil {
		return err
	}
	defer rows.Close()
	issues := make([]operatorReportIssue, 0, limit)
	next := ""
	for rows.Next() {
		if len(issues) == limit {
			next = issues[len(issues)-1].ID
			break
		}
		issue := operatorReportIssue{Stream: "settlement"}
		if err := rows.Scan(&issue.ID, &issue.Provider, &issue.TransactionID, &issue.OrderID, &issue.SubscriptionID, &issue.SourceStatus,
			&issue.Outcome, &issue.Status, &issue.FirstSeenAt, &issue.UpdatedAt, &issue.Attempts); err != nil {
			return err
		}
		issues = append(issues, issue)
	}
	return Respond(w, map[string]any{"issues": issues, "next_after": next}, rows.Err())
}

type operatorReportRetry struct {
	ID     string `json:"id"`
	Queued bool   `json:"queued"`
}

func (a *API) retryOperatorReportIssue(w http.ResponseWriter, r *http.Request, actor Identity) error {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw || r.URL.RawQuery != "" {
		return ErrInvalid
	}
	if err := a.authorizeOperator(r.Context(), actor, "purchases.read"); err != nil {
		return err
	}
	var input struct {
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	ctx := r.Context()
	receipt, err := recordOperatorChange(ctx, a.store, actor, reconcilePlatformPurchasePermission, r.Header.Get("Idempotency-Key"),
		"retry_platform_reconciliation", raw, input.Reason, nil, func(tx *sql.Tx) (operatorReportRetry, error) {
			var provider, state string
			err := tx.QueryRowContext(ctx, `SELECT provider_key,state FROM platform_report_entries
				WHERE id=$1 AND was_issue FOR UPDATE`, id).Scan(&provider, &state)
			if IsMissing(err) {
				return operatorReportRetry{}, ErrNotFound
			}
			if err != nil {
				return operatorReportRetry{}, err
			}
			if state != "open" {
				return operatorReportRetry{}, ErrConflict
			}
			if a.platforms[provider].Report.Provider == nil {
				return operatorReportRetry{}, errPlatformUnavailable
			}
			_, err = tx.ExecContext(ctx, `UPDATE platform_report_entries SET retry_at=statement_timestamp() WHERE id=$1`, id)
			return operatorReportRetry{ID: raw, Queued: err == nil}, err
		}, func(tx *sql.Tx) error {
			if err := requireOperatorPermissions(ctx, tx, actor, "purchases.read"); err != nil {
				return err
			}
			return lockAccessSession(ctx, tx, actor, access)
		})
	return Respond(w, receipt, err)
}
