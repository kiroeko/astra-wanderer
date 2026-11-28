// Package announcements persists and delivers operator announcements.
package announcements

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	DefaultPageSize = 32
	maxPageSize     = 100
)

var (
	ErrInvalid  = errors.New("invalid announcement")
	ErrConflict = errors.New("announcement request key has different content")
)

type Announcement struct {
	ID          string     `json:"id"`
	Audience    string     `json:"audience"`
	AccountID   string     `json:"account_id,omitempty"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	Status      string     `json:"status"`
	Delivered   int64      `json:"delivered"`
	CreatedBy   string     `json:"created_by"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type Request struct {
	Audience  string `json:"audience"`
	AccountID string `json:"account_id,omitempty"`
	Title     string `json:"title"`
	Body      string `json:"body"`
}

type Page struct {
	Announcements []Announcement `json:"announcements"`
	Next          string         `json:"next,omitempty"`
}

// Normalize trims the submitted text and checks its length and audience.
func (input Request) Normalize() (Request, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Body = strings.TrimSpace(input.Body)
	validAudience := input.Audience == "all" && input.AccountID == "" ||
		input.Audience == "account" && input.AccountID != ""
	if !validAudience || !validText(input.Title, 100) || !validText(input.Body, 2000) {
		return Request{}, ErrInvalid
	}
	return input, nil
}

func validText(value string, max int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= max &&
		!strings.ContainsRune(value, '\x00')
}

const columns = `id::text, audience, COALESCE(account_id, ''), title, body,
	CASE WHEN completed_at IS NOT NULL THEN 'complete' WHEN cursor_at IS NOT NULL THEN 'sending' ELSE 'queued' END,
	delivered, created_by, created_at, completed_at`

func scan(row interface{ Scan(...any) error }) (Announcement, error) {
	var item Announcement
	err := row.Scan(&item.ID, &item.Audience, &item.AccountID, &item.Title, &item.Body, &item.Status,
		&item.Delivered, &item.CreatedBy, &item.CreatedAt, &item.CompletedAt)
	return item, err
}

// Publish posts a normalized request under the caller's existing authorization
// transaction. created is false when this request replays an earlier receipt.
func Publish(ctx context.Context, tx *sql.Tx, actor, requestKey string, input Request) (Announcement, bool, error) {
	item, err := scan(tx.QueryRowContext(ctx, `INSERT INTO announcements
		(created_by, request_key, audience, account_id, title, body)
		VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6)
		ON CONFLICT (created_by, request_key) DO NOTHING RETURNING `+columns,
		actor, requestKey, input.Audience, input.AccountID, input.Title, input.Body))
	if !errors.Is(err, sql.ErrNoRows) {
		return item, err == nil, err
	}
	item, err = scan(tx.QueryRowContext(ctx, `SELECT `+columns+`
		FROM announcements WHERE created_by = $1 AND request_key = $2`, actor, requestKey))
	if err == nil && (item.Audience != input.Audience || item.AccountID != input.AccountID ||
		item.Title != input.Title || item.Body != input.Body) {
		return Announcement{}, false, ErrConflict
	}
	return item, false, err
}

func Get(ctx context.Context, db *sql.DB, id int64) (Announcement, error) {
	if id < 1 {
		return Announcement{}, ErrInvalid
	}
	return scan(db.QueryRowContext(ctx, `SELECT `+columns+` FROM announcements WHERE id = $1`, id))
}

func List(ctx context.Context, db *sql.DB, before int64, limit int) (Page, error) {
	if before < 0 || limit < 1 || limit > maxPageSize {
		return Page{}, ErrInvalid
	}
	page := Page{Announcements: make([]Announcement, 0, limit)}
	query := `SELECT ` + columns + ` FROM announcements`
	args := []any{limit + 1}
	if before != 0 {
		query += ` WHERE id < $2`
		args = append(args, before)
	}
	rows, err := db.QueryContext(ctx, query+` ORDER BY announcements.id DESC LIMIT $1`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Announcements) == limit {
			page.Next = page.Announcements[limit-1].ID
			break
		}
		item, err := scan(rows)
		if err != nil {
			return page, err
		}
		page.Announcements = append(page.Announcements, item)
	}
	return page, rows.Err()
}

// DeleteRecipient removes direct announcements as part of account deletion.
func DeleteRecipient(ctx context.Context, tx *sql.Tx, account string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM announcements WHERE account_id = $1`, account)
	return err
}
