package chat

import (
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type historyFilter struct {
	scope   string
	channel string
	sender  string
}

type OperatorMessage struct {
	chat.Message
	ID string `json:"id"`
}

type OperatorPage struct {
	Messages []OperatorMessage `json:"messages"`
	Older    string            `json:"older,omitempty"`
	Newer    string            `json:"newer,omitempty"`
}

func (f historyFilter) cursorPrefix() string {
	return "operator-chat:" + f.scope + ":" + f.channel + ":" + f.sender + ":"
}

func (f historyFilter) cursor(id uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(f.cursorPrefix() + strconv.FormatUint(id, 10)))
}

func (f historyFilter) parseCursor(raw string) (int64, error) {
	const maxCursorBytes = len("operator-chat:direct:") + (2*64 + 1) + 1 + 64 + 1 + 19
	if len(raw) > base64.RawURLEncoding.EncodedLen(maxCursorBytes) {
		return 0, chat.ErrInvalid
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(raw)
	if err != nil || base64.RawURLEncoding.EncodeToString(data) != raw {
		return 0, chat.ErrInvalid
	}
	id, found := strings.CutPrefix(string(data), f.cursorPrefix())
	if !found {
		return 0, chat.ErrInvalid
	}
	return parseMessageID(id)
}

type HistoryQuery struct {
	Scope, Channel, Sender string
	Before, After, Limit   string
}

func (s *Moderation) History(ctx context.Context, actor identity.Identity, query HistoryQuery) (OperatorPage, error) {
	filter := historyFilter{query.Scope, query.Channel, query.Sender}
	switch filter.scope {
	case "", "world", "room", "guild", "party", "direct":
	default:
		return OperatorPage{}, chat.ErrInvalid
	}
	if filter.channel != "" || filter.scope == "direct" {
		if _, err := chat.OperatorChannel(filter.scope, filter.channel); err != nil {
			return OperatorPage{}, err
		}
	}
	if filter.sender != "" && !keys.Valid(filter.sender, 64) {
		return OperatorPage{}, chat.ErrInvalid
	}
	if filter.scope == "direct" {
		if err := staff.Authorize(ctx, s.db, actor, "chat.private"); err != nil {
			return OperatorPage{}, err
		}
	}
	before, after := query.Before, query.After
	if before != "" && after != "" {
		return OperatorPage{}, chat.ErrInvalid
	}
	limit := chat.DefaultPageSize
	var err error
	if raw := query.Limit; raw != "" {
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 || strconv.Itoa(limit) != raw {
			return OperatorPage{}, chat.ErrInvalid
		}
	}
	var anchor int64
	if cursor := before + after; cursor != "" {
		anchor, err = filter.parseCursor(cursor)
		if err != nil {
			return OperatorPage{}, err
		}
	}
	return s.readOperatorChat(ctx, filter, anchor, after != "", limit)
}

func (s *Moderation) readOperatorChat(ctx context.Context, filter historyFilter, anchor int64, towardNewer bool,
	limit int) (OperatorPage, error) {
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
		return OperatorPage{}, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return OperatorPage{}, err
	}
	messages, err := readOperatorChatRows(rows, limit+1)
	if err != nil {
		return OperatorPage{}, err
	}
	page := OperatorPage{Messages: make([]OperatorMessage, 0, min(limit, len(messages)))}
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
			return OperatorPage{}, err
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
		page.Messages = append(page.Messages, OperatorMessage{message, strconv.FormatUint(message.ID, 10)})
	}
	return page, tx.Commit()
}

func readOperatorChatRows(rows *sql.Rows, limit int) ([]chat.Message, error) {
	defer rows.Close()
	messages := make([]chat.Message, 0, limit)
	for rows.Next() {
		message, err := chat.Scan(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	return messages, rows.Err()
}
