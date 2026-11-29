package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"
)

const (
	sendOnlineNotificationPermission = "notifications.send_online"
	sendOnlineNotificationAction     = "send_online_notification"
	maxOperatorOnlineRecipients      = 64
)

type operatorOnlineNotice struct {
	Audience   string   `json:"audience"`
	AccountIDs []string `json:"account_ids,omitempty"`
	Title      string   `json:"title"`
	Body       string   `json:"body"`
	Reason     string   `json:"reason"`
}

type operatorOnlineNoticeReceipt struct {
	QueuedFeeds int `json:"queued_feeds"`
}

func (input *operatorOnlineNotice) prepare() ([]byte, error) {
	if input.Audience != "all" && input.Audience != "accounts" ||
		input.Audience == "all" && len(input.AccountIDs) != 0 ||
		input.Audience == "accounts" && (len(input.AccountIDs) == 0 || len(input.AccountIDs) > maxOperatorOnlineRecipients) {
		return nil, ErrInvalid
	}
	slices.Sort(input.AccountIDs)
	for i, account := range input.AccountIDs {
		if !ValidKey(account, 64) || i > 0 && input.AccountIDs[i-1] == account {
			return nil, ErrInvalid
		}
	}
	if input.Audience == "all" {
		input.AccountIDs = nil
	}
	input.Title, input.Body = strings.TrimSpace(input.Title), strings.TrimSpace(input.Body)
	input.Reason = strings.TrimSpace(input.Reason)
	validText := func(value string, limit int) bool {
		return value != "" && !strings.ContainsRune(value, '\x00') && utf8.RuneCountInString(value) <= limit
	}
	if !validText(input.Title, 100) || !validText(input.Body, 1000) {
		return nil, ErrInvalid
	}
	data, err := json.Marshal(struct {
		Title string `json:"title"`
		Body  string `json:"body"`
	}{input.Title, input.Body})
	if err != nil {
		return nil, err
	}
	return prepareSingleOnlineNotification("operator_notice", data)
}

func (a *API) sendOperatorOnlineNotification(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	var input operatorOnlineNotice
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	payload, err := input.prepare()
	if err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	// Hash the exact canonical intent without keeping the message or account list in the audit.
	fingerprint, err := json.Marshal(input)
	if err != nil {
		return err
	}
	details := struct {
		Audience       string `json:"audience"`
		RecipientCount int    `json:"recipient_count,omitempty"`
	}{input.Audience, len(input.AccountIDs)}
	ctx := r.Context()
	receipt, err := recordOperatorChangeWithFingerprint(ctx, a.store, actor, sendOnlineNotificationPermission,
		r.Header.Get("Idempotency-Key"), sendOnlineNotificationAction, input.Audience, input.Reason, details, fingerprint, nil,
		func(tx *sql.Tx) (operatorOnlineNoticeReceipt, error) {
			count, err := queueOperatorOnlineNotice(ctx, tx, actor, access, input.AccountIDs, payload)
			return operatorOnlineNoticeReceipt{QueuedFeeds: count}, err
		})
	return Respond(w, receipt, err)
}

func queueOperatorOnlineNotice(ctx context.Context, tx *sql.Tx, actor Identity, access [32]byte, recipients []string, payload []byte) (int, error) {
	ids, onlineAccounts, err := onlineNotificationAudience(ctx, tx, recipients)
	if err != nil {
		return 0, err
	}
	if recipients == nil {
		err = lockOnlineBroadcastAccounts(ctx, tx, append(onlineAccounts, actor.ID))
	} else {
		locked := append(slices.Clone(recipients), actor.ID)
		slices.Sort(locked)
		err = lockAccounts(ctx, tx, slices.Compact(locked)...)
	}
	if err != nil {
		return 0, err
	}
	if err := requireOperatorPermissions(ctx, tx, actor, sendOnlineNotificationPermission); err != nil {
		return 0, err
	}
	if err := lockAccessSession(ctx, tx, actor, access); err != nil {
		return 0, err
	}
	if len(ids) == 0 {
		return 0, nil
	}
	return enqueueOnlineNotifications(ctx, tx, nil, ids, payload)
}
