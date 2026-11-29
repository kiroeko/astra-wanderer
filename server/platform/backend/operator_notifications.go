package backend

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

func parseOperatorInboxID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 || strconv.FormatInt(id, 10) != raw {
		return 0, ErrInvalid
	}
	return id, nil
}

func (s *Store) deleteOperatorNotification(ctx context.Context, actor Identity, id int64, reason string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := requireGrantAdmin(ctx, tx, actor.ID); err != nil {
			return struct{}{}, err
		}
		account, changed, err := inbox.DeleteOperatorTx(ctx, tx, id)
		if err != nil || !changed {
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
	a.operator("POST "+base+"/online", sendOnlineNotificationPermission, a.sendOperatorOnlineNotification)
	a.operator("GET "+base+"/{id}", "notifications.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		id, err := parseOperatorInboxID(r.PathValue("id"))
		if err != nil {
			return err
		}
		record, err := a.store.Inbox.OperatorGet(r.Context(), id)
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
	page, err := a.store.Inbox.OperatorList(r.Context(), account, before, limit)
	return Respond(w, page, err)
}
