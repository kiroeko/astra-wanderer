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
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
)

type chatChannel struct {
	scope string
	key   string
	peer  string
}

type ChatMessage struct {
	ID         uint64     `json:"id"`
	Sender     string     `json:"sender_id"`
	SenderName string     `json:"sender_name"`
	Scope      string     `json:"scope"`
	Channel    string     `json:"channel"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"created_at"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
}

type ChatPage struct {
	Messages []ChatMessage `json:"messages"`
	Older    string        `json:"older,omitempty"`
	Newer    string        `json:"newer"`
}

const defaultChatPageSize = 50

const chatColumns = `m.id, m.sender_id, a.display_name, m.scope, m.channel_key, COALESCE(m.edited_body, m.body), m.created_at, m.edited_at`

func scanChat(row rowScanner) (ChatMessage, error) {
	var message ChatMessage
	err := row.Scan(&message.ID, &message.Sender, &message.SenderName, &message.Scope, &message.Channel, &message.Body, &message.CreatedAt, &message.EditedAt)
	return message, err
}

func readChat(ctx context.Context, db rowQuery, id uint64) (ChatMessage, error) {
	message, err := scanChat(db.QueryRowContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m
		JOIN accounts a ON a.id = m.sender_id WHERE m.id = $1 AND m.removed_at IS NULL`, id))
	if IsMissing(err) {
		return ChatMessage{}, ErrNotFound
	}
	return message, err
}

func chatText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 512 || strings.ContainsAny(text, "\x00\r\n") {
		return "", ErrInvalid
	}
	return text, nil
}

func (s *Store) sendChat(ctx context.Context, user Identity, channel chatChannel, requestID, text string) (ChatMessage, error) {
	text, err := chatText(text)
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
	var previousID uint64
	var originalScope, originalChannel, originalText string
	err := tx.QueryRowContext(ctx, `SELECT id, scope, channel_key, body FROM chat_messages
		WHERE sender_id = $1 AND client_id = $2`, user.ID, requestID).Scan(&previousID, &originalScope, &originalChannel, &originalText)
	if err == nil {
		if originalScope != channel.scope || originalChannel != channel.key || originalText != text {
			return ChatMessage{}, ErrConflict
		}
		return readChat(ctx, tx, previousID)
	}
	if !IsMissing(err) {
		return ChatMessage{}, err
	}
	var temporary bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_temporary_receipts WHERE sender_id = $1 AND request_key = $2
		AND created_at > statement_timestamp() - INTERVAL '1 minute')`, user.ID, requestID).Scan(&temporary)
	if err != nil {
		return ChatMessage{}, err
	}
	if temporary {
		return ChatMessage{}, ErrConflict
	}
	if err := checkChatSendRate(ctx, tx, user.ID); err != nil {
		return ChatMessage{}, err
	}
	// Take the channel's transaction lock before allocating a message ID.
	// This keeps higher IDs from being visible before a lower ID commits.
	if err := markLive(ctx, tx, chatTopic(channel)); err != nil {
		return ChatMessage{}, err
	}
	var id uint64
	err = tx.QueryRowContext(ctx, `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, user.ID, channel.scope, channel.key, requestID, text).Scan(&id)
	if err != nil {
		return ChatMessage{}, err
	}
	if channel.peer != "" {
		if err := inbox.NotifyTx(ctx, tx, channel.peer, "chat/"+user.ID+"/"+requestID, "direct_message", map[string]any{
			"account_id": user.ID, "message_id": id,
		}); err != nil {
			return ChatMessage{}, err
		}
	}
	message, err := readChat(ctx, tx, id)
	if err != nil {
		return ChatMessage{}, err
	}
	_, err = queueChatDelivery(ctx, tx, channel, message, true)
	return message, err
}

func checkChatSendRate(ctx context.Context, tx *sql.Tx, account string) error {
	var sent int
	err := tx.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM chat_messages WHERE sender_id = $1 AND created_at > statement_timestamp() - INTERVAL '1 minute')
		+ (SELECT COUNT(*) FROM chat_temporary_receipts WHERE sender_id = $1 AND created_at > statement_timestamp() - INTERVAL '1 minute')`,
		account).Scan(&sent)
	if err != nil {
		return err
	}
	if sent >= 40 {
		return errRateLimited
	}
	return nil
}

// A nil edit withdraws the message. Editing keeps the original send request
// for retries; withdrawal keeps the message ID for pagination and deduplication.
func (s *Store) changeOwnChat(ctx context.Context, account string, channel chatChannel, id uint64, edit *string) (ChatMessage, error) {
	var text string
	if edit != nil {
		var err error
		text, err = chatText(*edit)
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
		return readChat(ctx, tx, id)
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
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id
		WHERE m.scope = $2 AND m.channel_key = $3 AND m.id `+comparison+` $4 AND m.removed_at IS NULL AND `+notBlockedSQL+
		` ORDER BY m.id `+direction+` LIMIT $5`, account, channel.scope, channel.key, sqlAnchor, limit+1)
	if err != nil {
		return ChatPage{}, err
	}
	defer rows.Close()
	page := ChatPage{Messages: make([]ChatMessage, 0, limit)}
	for rows.Next() {
		message, err := scanChat(rows)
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
