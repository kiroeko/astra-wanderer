package backend

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

type chatChannel struct {
	scope string
	key   string
	peer  string
}

type ChatMessage = chat.Message

type ChatPage struct {
	Messages []ChatMessage `json:"messages"`
	Older    string        `json:"older,omitempty"`
	Newer    string        `json:"newer"`
}

const defaultChatPageSize = 50

func (s *Store) sendChat(ctx context.Context, user Identity, channel chatChannel, requestID, text string) (ChatMessage, error) {
	text, err := chat.NormalizeText(text)
	if err != nil || !ValidKey(requestID, 96) {
		return ChatMessage{}, ErrInvalid
	}
	return InTx(ctx, s, func(tx *sql.Tx) (ChatMessage, error) {
		if err := lockChatWriter(ctx, tx, user.ID, channel); err != nil {
			return ChatMessage{}, err
		}
		return postPersistentChat(ctx, tx, user, channel, requestID, text)
	})
}

func lockChatWriter(ctx context.Context, tx *sql.Tx, account string, channel chatChannel) error {
	ids := []string{account}
	if channel.peer != "" {
		pair := orderedPair(account, channel.peer)
		ids = []string{pair.first, pair.second}
	}
	if err := lockAccounts(ctx, tx, ids...); err != nil {
		return err
	}
	return checkChatMutationAccess(ctx, tx, account, channel)
}

func postPersistentChat(ctx context.Context, tx *sql.Tx, user Identity, channel chatChannel, requestID, text string) (ChatMessage, error) {
	message, err := chat.PublishPersistentTx(ctx, tx, channel.destination(), user.ID, requestID, text)
	return message, chatError(err)
}

func (channel chatChannel) destination() chat.Channel {
	return chat.Channel{Scope: channel.scope, Key: channel.key, Peer: channel.peer}
}

func chatError(err error) error {
	switch err {
	case chat.ErrInvalid:
		return ErrInvalid
	case chat.ErrNotFound:
		return ErrNotFound
	case chat.ErrConflict:
		return ErrConflict
	case chat.ErrRateLimited:
		return errRateLimited
	default:
		return err
	}
}

// A nil edit withdraws the message. Editing keeps the original send request
// for retries; withdrawal keeps the message ID for pagination and deduplication.
func (s *Store) changeOwnChat(ctx context.Context, account string, channel chatChannel, id uint64, edit *string) (ChatMessage, error) {
	var text string
	if edit != nil {
		var err error
		text, err = chat.NormalizeText(*edit)
		if err != nil {
			return ChatMessage{}, err
		}
	}
	return InTx(ctx, s, func(tx *sql.Tx) (ChatMessage, error) {
		if err := checkChatMutationAccess(ctx, tx, account, channel); err != nil {
			return ChatMessage{}, err
		}
		if id > math.MaxInt64 {
			return ChatMessage{}, ErrNotFound
		}
		var removed bool
		err := tx.QueryRowContext(ctx, `SELECT removed_at IS NOT NULL FROM chat_messages
			WHERE id = $1 AND sender_id = $2 AND scope = $3 AND channel_key = $4 FOR UPDATE`,
			id, account, channel.scope, channel.key).Scan(&removed)
		if IsMissing(err) || err == nil && removed && edit != nil {
			return ChatMessage{}, ErrNotFound
		}
		if err != nil || removed {
			return ChatMessage{}, err
		}
		if edit == nil {
			return ChatMessage{}, removeChatMessage(ctx, tx, channel, id)
		}
		result, err := tx.ExecContext(ctx, `UPDATE chat_messages SET edited_body = $1, edited_at = statement_timestamp()
			WHERE id = $2 AND COALESCE(edited_body, body) COLLATE "C" <> $1`, text, id)
		if err := markLiveChange(ctx, tx, chatTopic(channel), result, err); err != nil {
			return ChatMessage{}, err
		}
		message, err := chat.Read(ctx, tx, id)
		return message, chatError(err)
	})
}

func removeChatMessage(ctx context.Context, tx *sql.Tx, channel chatChannel, id uint64) error {
	result, err := tx.ExecContext(ctx, `UPDATE chat_messages SET removed_at = statement_timestamp() WHERE id = $1 AND removed_at IS NULL`, id)
	return markLiveChange(ctx, tx, chatTopic(channel), result, err)
}

func chatCursor(channel chatChannel, id uint64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(chatTopic(channel) + ":" + strconv.FormatUint(id, 10)))
}

func chatCursorID(channel chatChannel, value string) (uint64, error) {
	if value == "" {
		return 0, nil
	}
	if len(value) > 256 {
		return 0, ErrInvalid
	}
	data, err := base64.RawURLEncoding.DecodeString(value)
	rest, ok := strings.CutPrefix(string(data), chatTopic(channel)+":")
	if err != nil || !ok {
		return 0, ErrInvalid
	}
	id, err := strconv.ParseUint(rest, 10, 64)
	if err != nil {
		return 0, ErrInvalid
	}
	return id, nil
}

func (s *Store) chatHistory(ctx context.Context, account string, channel chatChannel, before, after string, limit int) (ChatPage, error) {
	if err := checkChatAccess(ctx, s.db, account, channel); err != nil {
		return ChatPage{}, err
	}
	if before != "" && after != "" || limit < 1 || limit > 100 {
		return ChatPage{}, ErrInvalid
	}
	value, comparison, direction := before, "<", "DESC"
	if before == "" {
		value, comparison = after, ">"
		if after != "" {
			direction = "ASC"
		}
	}
	anchor, err := chatCursorID(channel, value)
	if err != nil {
		return ChatPage{}, err
	}
	// Message IDs are generated BIGINTs; v1 cursors may contain any uint64.
	sqlAnchor := min(anchor, uint64(math.MaxInt64))
	if anchor > math.MaxInt64 && before != "" {
		comparison = "<="
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+chat.Columns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id
		WHERE m.scope = $2 AND m.channel_key = $3 AND m.id `+comparison+` $4 AND m.removed_at IS NULL AND `+notBlockedSQL+
		` ORDER BY m.id `+direction+` LIMIT $5`, account, channel.scope, channel.key, sqlAnchor, limit+1)
	if err != nil {
		return ChatPage{}, err
	}
	defer rows.Close()
	page := ChatPage{Messages: make([]ChatMessage, 0, limit)}
	for rows.Next() {
		message, err := chat.Scan(rows)
		if err != nil {
			return ChatPage{}, err
		}
		page.Messages = append(page.Messages, message)
	}
	if err := rows.Err(); err != nil {
		return ChatPage{}, err
	}
	more := len(page.Messages) > limit
	if more {
		page.Messages = page.Messages[:limit]
	}
	if after == "" {
		slices.Reverse(page.Messages)
	}
	page.Newer = chatCursor(channel, anchor)
	if len(page.Messages) != 0 {
		page.Newer = chatCursor(channel, page.Messages[len(page.Messages)-1].ID)
		if after == "" && more || after != "" && anchor != 0 {
			page.Older = chatCursor(channel, page.Messages[0].ID)
		}
	}
	return page, nil
}

func checkChatAccess(ctx context.Context, db rowQuery, account string, channel chatChannel) error {
	if channel.scope == "guild" {
		_, err := guilds.Role(ctx, db, channel.key, account)
		if errors.Is(err, guilds.ErrForbidden) {
			return ErrForbidden
		}
		return err
	}
	if channel.peer == "" {
		return nil
	}
	pair := orderedPair(account, channel.peer)
	if err := ensureUnblocked(ctx, db, pair); err != nil {
		return err
	}
	friend, err := isFriend(ctx, db, pair)
	if err == nil && !friend {
		return ErrForbidden
	}
	return err
}

func checkChatMutationAccess(ctx context.Context, tx *sql.Tx, account string, channel chatChannel) error {
	if channel.scope != "guild" {
		return checkChatAccess(ctx, tx, account, channel)
	}
	// An in-flight chat write must finish before membership is removed.
	var role string
	err := tx.QueryRowContext(ctx, `SELECT member_role FROM guild_members WHERE guild_id = $1 AND account_id = $2 FOR SHARE`,
		channel.key, account).Scan(&role)
	if IsMissing(err) {
		return ErrForbidden
	}
	return err
}
