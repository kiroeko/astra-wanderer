package inbox

import (
	"context"
	"database/sql"
	"encoding/json"
	"strconv"
	"time"
)

type OperatorNotice struct {
	ID        string          `json:"id"`
	AccountID string          `json:"account_id"`
	Kind      string          `json:"kind"`
	Data      json.RawMessage `json:"data"`
	CreatedAt time.Time       `json:"created_at"`
	ReadAt    *time.Time      `json:"read_at"`
	DeletedAt *time.Time      `json:"deleted_at,omitempty"`
}

type OperatorPage struct {
	Notifications []OperatorNotice `json:"notifications"`
	Next          string           `json:"next,omitempty"`
}

const operatorNotificationColumns = `id::text, account_id, kind, body, created_at, read_at, deleted_at`

func scanOperatorNotification(row rowScanner) (OperatorNotice, error) {
	var record OperatorNotice
	var body []byte
	err := row.Scan(&record.ID, &record.AccountID, &record.Kind, &body, &record.CreatedAt, &record.ReadAt, &record.DeletedAt)
	if isMissing(err) {
		return OperatorNotice{}, ErrNotFound
	}
	record.Data = body
	return record, err
}

func (s Repository) OperatorList(ctx context.Context, account string, before int64, limit int) (OperatorPage, error) {
	if limit < 1 || limit > 100 || before < 0 {
		return OperatorPage{}, ErrInvalid
	}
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
		return OperatorPage{}, err
	}
	defer rows.Close()
	page := OperatorPage{Notifications: make([]OperatorNotice, 0, limit)}
	for rows.Next() {
		if len(page.Notifications) == limit {
			page.Next = page.Notifications[limit-1].ID
			break
		}
		record, err := scanOperatorNotification(rows)
		if err != nil {
			return OperatorPage{}, err
		}
		page.Notifications = append(page.Notifications, record)
	}
	return page, rows.Err()
}

// OperatorGet includes deleted notices so an audited action stays inspectable.
func (s Repository) OperatorGet(ctx context.Context, id int64) (OperatorNotice, error) {
	return scanOperatorNotification(s.db.QueryRowContext(ctx,
		`SELECT `+operatorNotificationColumns+` FROM notifications WHERE id = $1`, id))
}

// DeleteOperatorTx soft-deletes the notice and returns its owner and the
// change flag. The caller holds operator authorization and writes the audit.
func DeleteOperatorTx(ctx context.Context, tx *sql.Tx, id int64) (string, bool, error) {
	var account string
	err := tx.QueryRowContext(ctx, `UPDATE notifications SET deleted_at = statement_timestamp()
        WHERE id = $1 AND deleted_at IS NULL RETURNING account_id`, id).Scan(&account)
	if isMissing(err) {
		// The event key stays reserved for retries on other hosts.
		err = tx.QueryRowContext(ctx, `SELECT account_id FROM notifications WHERE id = $1`, id).Scan(&account)
		if isMissing(err) {
			err = ErrNotFound
		}
		return account, false, err
	}
	if err != nil {
		return "", false, err
	}
	return account, true, wake(ctx, tx, Topic(account))
}
