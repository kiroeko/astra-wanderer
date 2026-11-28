package backend

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type chatChannel struct {
	scope string
	key   string
	peer  string
}

type ChatMessage struct {
	ID         uint64    `json:"id"`
	Sender     string    `json:"sender_id"`
	SenderName string    `json:"sender_name"`
	Scope      string    `json:"scope"`
	Channel    string    `json:"channel"`
	Body       string    `json:"body"`
	CreatedAt  time.Time `json:"created_at"`
}

const chatColumns = `m.id, m.sender_id, a.display_name, m.scope, m.channel_key, m.body, m.created_at`

func scanChat(row rowScanner) (ChatMessage, error) {
	var message ChatMessage
	err := row.Scan(&message.ID, &message.Sender, &message.SenderName, &message.Scope, &message.Channel, &message.Body, &message.CreatedAt)
	return message, err
}

func (s *Store) sendChat(ctx context.Context, user Identity, channel chatChannel, requestID, text string) (ChatMessage, error) {
	text = strings.TrimSpace(text)
	if !validKey(requestID, 96) || text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 512 || strings.ContainsAny(text, "\x00\r\n") {
		return ChatMessage{}, ErrInvalid
	}
	return withTx(ctx, s, func(tx *sql.Tx) (ChatMessage, error) {
		ids := []string{user.ID}
		if channel.peer != "" {
			pair := orderedPair(user.ID, channel.peer)
			ids = []string{pair.first, pair.second}
		}
		if err := lockAccounts(ctx, tx, ids...); err != nil {
			return ChatMessage{}, err
		}
		if err := checkChatAccess(ctx, tx, user.ID, channel); err != nil {
			return ChatMessage{}, err
		}
		previous, err := scanChat(tx.QueryRowContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m
			JOIN accounts a ON a.id = m.sender_id WHERE m.sender_id = ? AND m.client_id = ?`, user.ID, requestID))
		if err == nil {
			if previous.Scope != channel.scope || previous.Channel != channel.key || previous.Body != text {
				return ChatMessage{}, ErrConflict
			}
			return previous, nil
		}
		if !isMissing(err) {
			return ChatMessage{}, err
		}
		var sent int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM chat_messages WHERE sender_id = ?
			AND created_at > UTC_TIMESTAMP(6) - INTERVAL 1 MINUTE`, user.ID).Scan(&sent); err != nil {
			return ChatMessage{}, err
		}
		if sent >= 40 {
			return ChatMessage{}, errRateLimited
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body) VALUES (?, ?, ?, ?, ?)`,
			user.ID, channel.scope, channel.key, requestID, text)
		if err != nil {
			return ChatMessage{}, err
		}
		id, err := result.LastInsertId()
		if err != nil {
			return ChatMessage{}, err
		}
		if channel.peer != "" {
			if err := notify(ctx, tx, channel.peer, "chat/"+user.ID+"/"+requestID, "direct_message", map[string]any{
				"account_id": user.ID, "message_id": id,
			}); err != nil {
				return ChatMessage{}, err
			}
		}
		if err := markLive(ctx, tx, chatTopic(channel)); err != nil {
			return ChatMessage{}, err
		}
		return scanChat(tx.QueryRowContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id WHERE m.id = ?`, id))
	})
}

func (s *Store) chatHistory(ctx context.Context, account string, channel chatChannel, after uint64) ([]ChatMessage, error) {
	if err := checkChatAccess(ctx, s.db, account, channel); err != nil {
		return nil, err
	}
	direction := "ASC"
	if after == 0 {
		direction = "DESC"
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+chatColumns+` FROM chat_messages m JOIN accounts a ON a.id = m.sender_id
		WHERE m.scope = ? AND m.channel_key = ? AND m.id > ? AND m.removed_at IS NULL AND `+notBlockedSQL+
		` ORDER BY m.id `+direction+` LIMIT 50`, channel.scope, channel.key, after, account, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]ChatMessage, 0, 50)
	for rows.Next() {
		message, err := scanChat(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, message)
	}
	if after == 0 {
		slices.Reverse(result)
	}
	return result, rows.Err()
}

func checkChatAccess(ctx context.Context, db rowQuery, account string, channel chatChannel) error {
	if channel.scope == "guild" {
		_, err := guildRole(ctx, db, channel.key, account)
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
