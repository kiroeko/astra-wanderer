package backend

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
)

func announcementError(err error) error {
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return ErrNotFound
	case errors.Is(err, announcements.ErrInvalid):
		return ErrInvalid
	case errors.Is(err, announcements.ErrConflict):
		return ErrConflict
	default:
		return err
	}
}

func (s *Store) publishAnnouncement(ctx context.Context, actor, requestKey string, input announcements.Request) (announcements.Announcement, error) {
	input, err := input.Normalize()
	if err != nil || input.AccountID != "" && !ValidKey(input.AccountID, 64) || !ValidKey(requestKey, 64) {
		return announcements.Announcement{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (announcements.Announcement, error) {
		accounts := []string{actor}
		if input.AccountID != "" && input.AccountID != actor {
			accounts = append(accounts, input.AccountID)
			slices.Sort(accounts)
		}
		if err := lockAccounts(ctx, tx, accounts...); err != nil {
			return announcements.Announcement{}, err
		}
		if err := staff.RequireActiveAdminTx(ctx, tx, actor); err != nil {
			return announcements.Announcement{}, err
		}

		item, created, err := announcements.Publish(ctx, tx, actor, requestKey, input)
		if !created || err != nil {
			return item, announcementError(err)
		}
		details := struct {
			Audience  string `json:"audience"`
			AccountID string `json:"account_id,omitempty"`
		}{item.Audience, item.AccountID}
		return item, writeCompletedAudit(ctx, tx, actor, "publish_announcement", item.ID, details)
	})
}

func (a *API) registerAnnouncementRoutes() {
	a.operator("GET /v1/admin/announcements", "announcements.read", a.listOperatorAnnouncements)
	a.operator("GET /v1/admin/announcements/{id}", "announcements.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id, err := httpjson.PositiveInt64(r.PathValue("id"))
		if err != nil {
			return err
		}
		item, err := announcements.Get(r.Context(), a.store.db, id)
		return Respond(w, item, announcementError(err))
	})
	a.operator("POST /v1/admin/announcements", "announcements.send", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input announcements.Request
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
		before, err = httpjson.PositiveInt64(raw)
		if err != nil {
			return err
		}
	}
	limit := announcements.DefaultPageSize
	if raw := query.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil {
			return ErrInvalid
		}
	}
	page, err := announcements.List(r.Context(), a.store.db, before, limit)
	return Respond(w, page, announcementError(err))
}

func (s *Store) deliverAnnouncementBatch(ctx context.Context) (bool, error) {
	return InTx(ctx, s, func(tx *sql.Tx) (bool, error) {
		return announcements.DeliverBatch(ctx, tx, inbox.Topic(""))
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
