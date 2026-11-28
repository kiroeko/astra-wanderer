package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	announcementBatchSize = 128
	announcementPageSize  = 32
	announcementKind      = "announcement"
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

type announcementRequest struct {
	Audience  string `json:"audience"`
	AccountID string `json:"account_id,omitempty"`
	Title     string `json:"title"`
	Body      string `json:"body"`
}

type announcementPage struct {
	Announcements []Announcement `json:"announcements"`
	Next          string         `json:"next,omitempty"`
}

const announcementColumns = `id::text, audience, COALESCE(account_id, ''), title, body,
	CASE WHEN completed_at IS NOT NULL THEN 'complete' WHEN cursor_at IS NOT NULL THEN 'sending' ELSE 'queued' END,
	delivered, created_by, created_at, completed_at`

func scanAnnouncement(row rowScanner) (Announcement, error) {
	var item Announcement
	err := row.Scan(&item.ID, &item.Audience, &item.AccountID, &item.Title, &item.Body, &item.Status,
		&item.Delivered, &item.CreatedBy, &item.CreatedAt, &item.CompletedAt)
	if IsMissing(err) {
		return Announcement{}, ErrNotFound
	}
	return item, err
}

func (input announcementRequest) valid() bool {
	validAudience := input.Audience == "all" && input.AccountID == "" ||
		input.Audience == "account" && ValidKey(input.AccountID, 64)
	return validAudience && validAnnouncementText(input.Title, 100) && validAnnouncementText(input.Body, 2000)
}

func validAnnouncementText(value string, max int) bool {
	return value != "" && utf8.ValidString(value) && utf8.RuneCountInString(value) <= max &&
		!strings.ContainsRune(value, '\x00')
}

func (s *Store) publishAnnouncement(ctx context.Context, actor, requestKey string, input announcementRequest) (Announcement, error) {
	input.Title = strings.TrimSpace(input.Title)
	input.Body = strings.TrimSpace(input.Body)
	if !input.valid() || !ValidKey(requestKey, 64) {
		return Announcement{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (Announcement, error) {
		accounts := []string{actor}
		if input.AccountID != "" && input.AccountID != actor {
			accounts = append(accounts, input.AccountID)
			slices.Sort(accounts)
		}
		if err := lockAccounts(ctx, tx, accounts...); err != nil {
			return Announcement{}, err
		}
		if err := requireGrantAdmin(ctx, tx, actor); err != nil {
			return Announcement{}, err
		}

		item, err := scanAnnouncement(tx.QueryRowContext(ctx, `INSERT INTO announcements
			(created_by, request_key, audience, account_id, title, body)
			VALUES ($1, $2, $3, NULLIF($4, ''), $5, $6)
			ON CONFLICT (created_by, request_key) DO NOTHING RETURNING `+announcementColumns,
			actor, requestKey, input.Audience, input.AccountID, input.Title, input.Body))
		if err == ErrNotFound {
			item, err = scanAnnouncement(tx.QueryRowContext(ctx, `SELECT `+announcementColumns+`
				FROM announcements WHERE created_by = $1 AND request_key = $2`, actor, requestKey))
			if err == nil && (item.Audience != input.Audience || item.AccountID != input.AccountID ||
				item.Title != input.Title || item.Body != input.Body) {
				return Announcement{}, ErrConflict
			}
			return item, err
		}
		if err != nil {
			return Announcement{}, err
		}
		details := struct {
			Audience  string `json:"audience"`
			AccountID string `json:"account_id,omitempty"`
		}{item.Audience, item.AccountID}
		return item, writeCompletedAudit(ctx, tx, actor, "publish_announcement", item.ID, details)
	})
}

func (s *Store) announcement(ctx context.Context, id int64) (Announcement, error) {
	return scanAnnouncement(s.db.QueryRowContext(ctx, `SELECT `+announcementColumns+`
		FROM announcements WHERE id = $1`, id))
}

func (s *Store) listAnnouncements(ctx context.Context, before int64, limit int) (announcementPage, error) {
	page := announcementPage{Announcements: make([]Announcement, 0, limit)}
	query := `SELECT ` + announcementColumns + ` FROM announcements`
	args := []any{limit + 1}
	if before != 0 {
		query += ` WHERE announcements.id < $2`
		args = append(args, before)
	}
	rows, err := s.db.QueryContext(ctx, query+` ORDER BY announcements.id DESC LIMIT $1`, args...)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(page.Announcements) == limit {
			page.Next = page.Announcements[limit-1].ID
			break
		}
		item, err := scanAnnouncement(rows)
		if err != nil {
			return page, err
		}
		page.Announcements = append(page.Announcements, item)
	}
	return page, rows.Err()
}

func (a *API) registerAnnouncementRoutes() {
	a.operator("GET /v1/admin/announcements", "announcements.read", a.listOperatorAnnouncements)
	a.operator("GET /v1/admin/announcements/{id}", "announcements.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id, err := parseOperatorInboxID(r.PathValue("id"))
		if err != nil {
			return err
		}
		item, err := a.store.announcement(r.Context(), id)
		return Respond(w, item, err)
	})
	a.operator("POST /v1/admin/announcements", "announcements.send", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input announcementRequest
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		item, err := a.store.publishAnnouncement(r.Context(), user.ID, r.Header.Get("Idempotency-Key"), input)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, item)
		return nil
	})
}

func (a *API) listOperatorAnnouncements(w http.ResponseWriter, r *http.Request, _ Identity) error {
	query := r.URL.Query()
	var before int64
	var err error
	if raw := query.Get("before"); raw != "" {
		before, err = parseOperatorInboxID(raw)
		if err != nil {
			return err
		}
	}
	limit := announcementPageSize
	if raw := query.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			return ErrInvalid
		}
	}
	page, err := a.store.listAnnouncements(r.Context(), before, limit)
	return Respond(w, page, err)
}

type announcementNotice struct {
	FormatVersion uint32 `json:"format_version"`
	Data          struct {
		ID    string `json:"announcement_id"`
		Title string `json:"title"`
		Body  string `json:"body"`
	} `json:"data"`
}

func (s *Store) deliverAnnouncementBatch(ctx context.Context) (bool, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (bool, error) {
		var id int64
		var account, title, body, cursorID string
		var cutoff time.Time
		var cursorAt *time.Time
		err := tx.QueryRowContext(ctx, `SELECT id, COALESCE(account_id, ''), title, body, created_at, cursor_at, cursor_id
			FROM announcements WHERE completed_at IS NULL ORDER BY id LIMIT 1 FOR UPDATE SKIP LOCKED`).
			Scan(&id, &account, &title, &body, &cutoff, &cursorAt, &cursorID)
		if IsMissing(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}

		notice := announcementNotice{FormatVersion: 1}
		notice.Data.ID = strconv.FormatInt(id, 10)
		notice.Data.Title, notice.Data.Body = title, body
		payload, err := json.Marshal(notice)
		if err != nil {
			return false, err
		}
		var selected, delivered int
		recipientBound := any(cutoff)
		recipientFilter := `WHERE created_at <= $1 AND (created_at, id) > (COALESCE($2::timestamptz, '-infinity'), $3)`
		if account != "" {
			recipientBound, recipientFilter = account, `WHERE id = $1`
		}
		// Use one extra candidate to detect exhaustion without creating another job.
		// Inserted recipients alone get a new inbox revision, and each account's
		// event key survives a soft delete.
		err = tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
			SELECT id, created_at FROM accounts `+recipientFilter+` ORDER BY created_at, id LIMIT $4 + 1
		), recipients AS MATERIALIZED (
			SELECT id, created_at FROM candidates ORDER BY created_at, id LIMIT $4
		), inserted AS (
			INSERT INTO notifications (account_id, event_key, kind, body)
			SELECT id, $5, $6, $7::jsonb FROM recipients ORDER BY id
			ON CONFLICT (account_id, event_key) DO NOTHING RETURNING account_id
		), woken AS (
			INSERT INTO live_topics (topic)
			SELECT $8 || account_id FROM inserted ORDER BY account_id
			ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1
		), last_recipient AS (
			SELECT id, created_at FROM recipients ORDER BY created_at DESC, id DESC LIMIT 1
		)
		SELECT (SELECT COUNT(*) FROM candidates), (SELECT COUNT(*) FROM inserted),
			COALESCE((SELECT created_at FROM last_recipient), $2),
			COALESCE((SELECT id FROM last_recipient), $3)`,
			recipientBound, cursorAt, cursorID, announcementBatchSize, "announcement:"+notice.Data.ID,
			announcementKind, payload, inboxTopic("")).Scan(&selected, &delivered, &cursorAt, &cursorID)
		if err != nil {
			return false, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE announcements
			SET delivered = delivered + $2, cursor_at = $3, cursor_id = $4,
				completed_at = CASE WHEN $5 THEN statement_timestamp() ELSE NULL END
			WHERE id = $1`, id, delivered, cursorAt, cursorID, selected <= announcementBatchSize)
		return true, err
	})
}

// RunAnnouncements delivers committed announcements in bounded inbox batches.
// Any host can resume where a previous worker stopped.
func (a *API) RunAnnouncements(ctx context.Context) {
	const (
		idleDelay  = time.Second
		batchDelay = 50 * time.Millisecond
	)
	for ctx.Err() == nil {
		attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
		worked, err := a.store.deliverAnnouncementBatch(attempt)
		cancel()

		delay := idleDelay
		if err != nil && ctx.Err() == nil {
			a.logger.Error("Announcement delivery delayed", "error", err)
		} else if worked {
			delay = batchDelay
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}
