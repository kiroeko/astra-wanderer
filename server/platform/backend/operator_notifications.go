package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type operatorNotification struct {
	ID        string          `json:"id"`
	AccountID string          `json:"account_id"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
	ReadAt    *time.Time      `json:"read_at"`
	DeletedAt *time.Time      `json:"deleted_at,omitempty"`
}

type operatorNotificationPage struct {
	Notifications []operatorNotification `json:"notifications"`
	Next          string                 `json:"next,omitempty"`
}

const operatorNotificationColumns = `id::text, account_id, kind, body, created_at, read_at, deleted_at`

func scanOperatorNotification(row rowScanner) (operatorNotification, error) {
	var record operatorNotification
	var body []byte
	err := row.Scan(&record.ID, &record.AccountID, &record.Kind, &body, &record.CreatedAt, &record.ReadAt, &record.DeletedAt)
	if IsMissing(err) {
		return operatorNotification{}, ErrNotFound
	}
	record.Data = body
	return record, err
}

func parseOperatorInboxID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalid
	}
	return id, nil
}

func (s *Store) listOperatorNotifications(ctx context.Context, account string, before int64, limit int) (operatorNotificationPage, error) {
	query := `SELECT ` + operatorNotificationColumns + ` FROM notifications WHERE deleted_at IS NULL`
	args := []any{limit + 1}
	if account != "" {
		query += " AND account_id = $2"
		args = append(args, account)
	}
	if before != 0 {
		args = append(args, before)
		query += " AND id < $" + strconv.Itoa(len(args))
	}
	// Sort the bigint column, since the selected ID is text on the wire.
	query += " ORDER BY notifications.id DESC LIMIT $1"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return operatorNotificationPage{}, err
	}
	defer rows.Close()
	page := operatorNotificationPage{Notifications: make([]operatorNotification, 0, limit)}
	for rows.Next() {
		if len(page.Notifications) == limit {
			page.Next = page.Notifications[limit-1].ID
			break
		}
		record, err := scanOperatorNotification(rows)
		if err != nil {
			return operatorNotificationPage{}, err
		}
		page.Notifications = append(page.Notifications, record)
	}
	return page, rows.Err()
}

func (s *Store) deleteOperatorNotification(ctx context.Context, actor Identity, id int64, reason string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := requireGrantAdmin(ctx, tx, actor.ID); err != nil {
			return struct{}{}, err
		}
		var account string
		err := tx.QueryRowContext(ctx, `UPDATE notifications SET deleted_at = statement_timestamp()
			WHERE id = $1 AND deleted_at IS NULL RETURNING account_id`, id).Scan(&account)
		if IsMissing(err) {
			// Keep event keys and allow the same deletion to be retried on another host.
			err = tx.QueryRowContext(ctx, `SELECT account_id FROM notifications WHERE id = $1`, id).Scan(&account)
			if IsMissing(err) {
				err = ErrNotFound
			}
			return struct{}{}, err
		}
		if err != nil {
			return struct{}{}, err
		}
		if err := markLive(ctx, tx, inboxTopic(account)); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, actor.ID, "delete_notification", strconv.FormatInt(id, 10), struct {
			AccountID string `json:"account_id"`
			Reason    string `json:"reason"`
		}{account, reason})
	})
	return err
}

func (a *API) registerOperatorNotificationRoutes() {
	const base = "/v1/admin/notifications"
	a.operator("GET "+base, "notifications.read", a.operatorNotificationList)
	a.operator("GET "+base+"/{id}", "notifications.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id, err := parseOperatorInboxID(r.PathValue("id"))
		if err != nil {
			return err
		}
		record, err := scanOperatorNotification(a.store.db.QueryRowContext(r.Context(),
			`SELECT `+operatorNotificationColumns+` FROM notifications WHERE id = $1`, id))
		return Respond(w, record, err)
	})
	a.operator("DELETE "+base+"/{id}", "notifications.delete", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		id, err := parseOperatorInboxID(r.PathValue("id"))
		if err != nil {
			return err
		}
		var input struct {
			Reason string `json:"reason"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		reason := strings.TrimSpace(input.Reason)
		if reason == "" || utf8.RuneCountInString(reason) > 160 || strings.ContainsRune(reason, '\x00') {
			return ErrInvalid
		}
		return emptyResponse(w, a.store.deleteOperatorNotification(r.Context(), actor, id, reason))
	})
}

func (a *API) operatorNotificationList(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrInvalid
	}
	for key, values := range query {
		if len(values) != 1 || key != "account_id" && key != "before" && key != "limit" {
			return ErrInvalid
		}
	}
	account := query.Get("account_id")
	if account != "" && !ValidKey(account, 64) {
		return ErrInvalid
	}
	var before int64
	if query.Has("before") {
		before, err = parseOperatorInboxID(query.Get("before"))
		if err != nil {
			return err
		}
	}
	limit := 32
	if query.Has("limit") {
		limit, err = strconv.Atoi(query.Get("limit"))
		if err != nil || limit < 1 || limit > 100 {
			return ErrInvalid
		}
	}
	page, err := a.store.listOperatorNotifications(r.Context(), account, before, limit)
	return Respond(w, page, err)
}
