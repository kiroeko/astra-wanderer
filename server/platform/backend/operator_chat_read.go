package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
)

type operatorChatFilter struct {
	scope   string
	channel string
	sender  string
}

type operatorChatMessage struct {
	ChatMessage
	ID string `json:"id"`
}

type operatorChatPage struct {
	Messages []operatorChatMessage `json:"messages"`
	Older    string                `json:"older,omitempty"`
	Newer    string                `json:"newer,omitempty"`
}

func (f operatorChatFilter) cursorPrefix() string {
	return "operator-chat:" + f.scope + ":" + f.channel + ":" + f.sender + ":"
}

func (f operatorChatFilter) cursor(id uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(f.cursorPrefix() + strconv.FormatUint(id, 10)))
}

func (f operatorChatFilter) parseCursor(raw string) (int64, error) {
	const maxCursorBytes = len("operator-chat:direct:") + (2*64 + 1) + 1 + 64 + 1 + 19
	if len(raw) > base64.RawURLEncoding.EncodedLen(maxCursorBytes) {
		return 0, ErrInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || base64.RawURLEncoding.EncodeToString(data) != raw {
		return 0, ErrInvalid
	}
	id, found := strings.CutPrefix(string(data), f.cursorPrefix())
	if !found {
		return 0, ErrInvalid
	}
	return parseOperatorChatMessageID(id)
}

func (a *API) operatorChatHistory(w http.ResponseWriter, r *http.Request, actor Identity) error {
	params, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return ErrInvalid
	}
	for key, values := range params {
		if len(values) != 1 {
			return ErrInvalid
		}
		switch key {
		case "scope", "channel", "sender_id", "before", "after", "limit":
		default:
			return ErrInvalid
		}
	}
	filter := operatorChatFilter{params.Get("scope"), params.Get("channel"), params.Get("sender_id")}
	switch filter.scope {
	case "", "world", "room", "guild", "party", "direct":
	default:
		return ErrInvalid
	}
	if filter.channel != "" || filter.scope == "direct" {
		if _, err := parseOperatorChatChannel(filter.scope, filter.channel); err != nil {
			return err
		}
	}
	if filter.sender != "" && !ValidKey(filter.sender, 64) {
		return ErrInvalid
	}
	if filter.scope == "direct" {
		if err := a.authorizeOperator(r.Context(), actor, "chat.private"); err != nil {
			return err
		}
	}
	before, after := params.Get("before"), params.Get("after")
	if before != "" && after != "" {
		return ErrInvalid
	}
	limit := defaultChatPageSize
	if raw := params.Get("limit"); raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != raw {
			return ErrInvalid
		}
	}
	var anchor int64
	if cursor := before + after; cursor != "" {
		anchor, err = filter.parseCursor(cursor)
		if err != nil {
			return err
		}
	}
	page, err := a.store.readOperatorChat(r.Context(), filter, anchor, after != "", limit)
	return Respond(w, page, err)
}

func (s *Store) readOperatorChat(ctx context.Context, filter operatorChatFilter, anchor int64, towardNewer bool,
	limit int) (operatorChatPage, error) {
	const table = " FROM chat_messages m"
	where := " WHERE m.removed_at IS NULL"
	args := make([]any, 0, 5)
	bind := func(value any) string {
		args = append(args, value)
		return fmt.Sprintf("$%d", len(args))
	}
	if filter.scope == "" {
		where += " AND m.scope <> 'direct'"
	} else {
		where += " AND m.scope = " + bind(filter.scope)
	}
	if filter.channel != "" {
		where += " AND m.channel_key = " + bind(filter.channel)
	}
	if filter.sender != "" {
		where += " AND m.sender_id = " + bind(filter.sender)
	}
	filterArgs := len(args)
	comparison, order, opposite := "<", " DESC", ">"
	if towardNewer {
		comparison, order, opposite = ">", " ASC", "<"
	}
	pageWhere := where
	if anchor != 0 {
		pageWhere += " AND m.id " + comparison + " " + bind(anchor)
	}
	query := "SELECT " + chat.Columns + table + " JOIN accounts a ON a.id = m.sender_id" + pageWhere +
		" ORDER BY m.id" + order + " LIMIT " + bind(limit+1)

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return operatorChatPage{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return operatorChatPage{}, err
	}
	messages, err := readOperatorChatRows(rows, limit+1)
	if err != nil {
		return operatorChatPage{}, err
	}
	page := operatorChatPage{Messages: make([]operatorChatMessage, 0, min(limit, len(messages)))}
	if len(messages) == 0 {
		return page, tx.Commit()
	}
	more := len(messages) > limit
	if more {
		messages = messages[:limit]
	}
	var otherSide bool
	if anchor != 0 {
		// Read both cursor boundaries in the same snapshot as the messages.
		args = args[:filterArgs]
		query := "SELECT EXISTS(SELECT 1" + table + where + " AND m.id " + opposite + " " + bind(messages[0].ID) + ")"
		if err := tx.QueryRowContext(ctx, query, args...).Scan(&otherSide); err != nil {
			return operatorChatPage{}, err
		}
	}
	older, newer := more, otherSide
	if towardNewer {
		slices.Reverse(messages)
		older, newer = otherSide, more
	}
	if older {
		page.Older = filter.cursor(messages[len(messages)-1].ID)
	}
	if newer {
		page.Newer = filter.cursor(messages[0].ID)
	}
	for _, message := range messages {
		page.Messages = append(page.Messages, operatorChatMessage{message, strconv.FormatUint(message.ID, 10)})
	}
	return page, tx.Commit()
}

func readOperatorChatRows(rows *sql.Rows, limit int) ([]ChatMessage, error) {
	defer rows.Close()
	messages := make([]ChatMessage, 0, limit)
	for rows.Next() {
		message, err := chat.Scan(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
