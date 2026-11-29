// Package chat owns the ordered publication of chat history and live deliveries.
package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

var (
	ErrInvalid     = postgres.ErrInvalid
	ErrNotFound    = postgres.ErrNotFound
	ErrConflict    = postgres.ErrConflict
	ErrRateLimited = postgres.ErrLimit
	ErrForbidden   = identity.ErrForbidden
)

type Channel struct{ Scope, Key, Peer string }

type Message struct {
	ID         uint64     `json:"id"`
	Sender     string     `json:"sender_id"`
	SenderName string     `json:"sender_name"`
	Scope      string     `json:"scope"`
	Channel    string     `json:"channel"`
	Body       string     `json:"body"`
	CreatedAt  time.Time  `json:"created_at"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
}

type Delivery struct {
	Sequence   uint64  `json:"sequence"`
	Persistent bool    `json:"persistent"`
	Message    Message `json:"message"`
}

const Columns = `m.id, m.sender_id, a.display_name, m.scope, m.channel_key, COALESCE(m.edited_body, m.body), m.created_at, m.edited_at`

func Scan(row interface{ Scan(...any) error }) (Message, error) {
	var message Message
	err := row.Scan(&message.ID, &message.Sender, &message.SenderName, &message.Scope, &message.Channel, &message.Body, &message.CreatedAt, &message.EditedAt)
	return message, err
}

func Read(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, id uint64) (Message, error) {
	message, err := Scan(db.QueryRowContext(ctx, `SELECT `+Columns+` FROM chat_messages m
		JOIN accounts a ON a.id = m.sender_id WHERE m.id = $1 AND m.removed_at IS NULL`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return message, err
}

func NormalizeText(text string) (string, error) {
	text = strings.TrimSpace(text)
	if text == "" || !utf8.ValidString(text) || utf8.RuneCountInString(text) > 512 || strings.ContainsAny(text, "\x00\r\n") {
		return "", ErrInvalid
	}
	return text, nil
}

func HistoryTopic(scope, key string) string  { return "chat:" + scope + ":" + key }
func DeliveryTopic(scope, key string) string { return "chat-delivery:" + scope + ":" + key }

// PublishPersistentTx commits a history message, live revision and delivery
// in one transaction. The caller has locked the sender and authorized the
// channel; a direct message also requires the peer's account lock.
func (s Repository) PublishPersistentTx(ctx context.Context, tx *sql.Tx, channel Channel, sender, requestID, text string) (Message, error) {
	text, err := NormalizeText(text)
	if err != nil || !keys.Valid(requestID, 96) {
		return Message{}, ErrInvalid
	}
	var previousID uint64
	var originalScope, originalChannel, originalText string
	err = tx.QueryRowContext(ctx, `SELECT id, scope, channel_key, body FROM chat_messages
		WHERE sender_id = $1 AND client_id = $2`, sender, requestID).Scan(&previousID, &originalScope, &originalChannel, &originalText)
	if err == nil {
		if originalScope != channel.Scope || originalChannel != channel.Key || originalText != text {
			return Message{}, ErrConflict
		}
		return Read(ctx, tx, previousID)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Message{}, err
	}
	if s.effects.JoinedDelivery {
		var temporary bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM chat_temporary_receipts WHERE sender_id = $1 AND request_key = $2
			AND created_at > statement_timestamp() - INTERVAL '1 minute')`, sender, requestID).Scan(&temporary)
		if err != nil {
			return Message{}, err
		}
		if temporary {
			return Message{}, ErrConflict
		}
	}
	if err := checkChatSendRate(ctx, tx, sender); err != nil {
		return Message{}, err
	}
	// Take the channel's transaction lock before allocating a message ID.
	// This keeps higher IDs from being visible before a lower ID commits.
	if err := topics.Advance(ctx, tx, HistoryTopic(channel.Scope, channel.Key)); err != nil {
		return Message{}, err
	}
	var id uint64
	err = tx.QueryRowContext(ctx, `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body)
		VALUES ($1, $2, $3, $4, $5) RETURNING id`, sender, channel.Scope, channel.Key, requestID, text).Scan(&id)
	if err != nil {
		return Message{}, err
	}
	if channel.Peer != "" && s.effects.NotifyDirect != nil {
		if err := s.effects.NotifyDirect(ctx, tx, channel.Peer, "chat/"+sender+"/"+requestID, "direct_message", map[string]any{
			"account_id": sender, "message_id": id,
		}); err != nil {
			return Message{}, err
		}
	}
	message, err := Read(ctx, tx, id)
	if err != nil || !s.effects.JoinedDelivery {
		return message, err
	}
	_, err = queueDelivery(ctx, tx, channel, message, true)
	return message, err
}

// PublishTemporaryTx publishes only to active members, with a short-lived
// receipt. The caller validates membership and locks the sender.
func PublishTemporaryTx(ctx context.Context, tx *sql.Tx, channel Channel, sender, displayName, owner, request, text string) (Message, uint64, error) {
	text, err := NormalizeText(text)
	if err != nil || !keys.Valid(request, 96) {
		return Message{}, 0, ErrInvalid
	}
	fingerprint := sha256.Sum256([]byte(owner + ":" + DeliveryTopic(channel.Scope, channel.Key) + ":" + text))
	message := Message{Sender: sender, SenderName: displayName, Scope: channel.Scope, Channel: channel.Key, Body: text}
	var sequence uint64
	var previous []byte
	err = tx.QueryRowContext(ctx, `SELECT sequence, payload_hash, created_at FROM chat_temporary_receipts
		WHERE sender_id = $1 AND request_key = $2 AND created_at > statement_timestamp() - INTERVAL '1 minute'`,
		sender, request).Scan(&sequence, &previous, &message.CreatedAt)
	if err == nil {
		if !bytes.Equal(previous, fingerprint[:]) {
			return Message{}, 0, ErrConflict
		}
		return message, sequence, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return Message{}, 0, err
	}
	var persistent bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM chat_messages WHERE sender_id = $1 AND client_id = $2),
		statement_timestamp()`, sender, request).Scan(&persistent, &message.CreatedAt); err != nil {
		return Message{}, 0, err
	}
	if persistent {
		return Message{}, 0, ErrConflict
	}
	if err := checkChatSendRate(ctx, tx, sender); err != nil {
		return Message{}, 0, err
	}
	sequence, err = queueDelivery(ctx, tx, channel, message, false)
	if err != nil {
		return Message{}, 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO chat_temporary_receipts (sender_id, request_key, payload_hash, sequence, created_at)
		VALUES ($1, $2, $3, $4, $5) ON CONFLICT (sender_id, request_key) DO UPDATE SET
		payload_hash = EXCLUDED.payload_hash, sequence = EXCLUDED.sequence, created_at = EXCLUDED.created_at`,
		sender, request, fingerprint[:], sequence, message.CreatedAt)
	return message, sequence, err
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
		return ErrRateLimited
	}
	return nil
}

const (
	maxChatDeliveryRecipients = 4096
	retainedChatDeliveries    = 64
)

func queueDelivery(ctx context.Context, tx *sql.Tx, channel Channel, message Message, persistent bool) (uint64, error) {
	var recipients []string
	err := tx.QueryRowContext(ctx, `SELECT ARRAY(SELECT p.owner_id::text FROM chat_channel_presence p`+channelPresenceAuthority(channel.Scope)+`
		AND p.channel_scope = $1 AND p.channel_key = $2 AND p.delivery <> ''
		AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id, b.target_id) IN ((a.id, $3), ($3, a.id)))
		ORDER BY p.owner_id LIMIT $4)`, channel.Scope, channel.Key, message.Sender, maxChatDeliveryRecipients+1).Scan(&recipients)
	if err != nil {
		return 0, err
	}
	if len(recipients) == 0 || len(recipients) > maxChatDeliveryRecipients {
		if persistent {
			// The inbox remains available even if the live projection is full.
			return 0, nil
		}
		if len(recipients) == 0 {
			return 0, identity.ErrForbidden
		}
		return 0, ErrRateLimited
	}
	// Allocate sequences under the same per-channel row lock used to publish
	// committed revisions. A higher sequence cannot be visible first.
	sequence, err := topics.NextTx(ctx, tx, DeliveryTopic(channel.Scope, channel.Key))
	if err != nil {
		return 0, err
	}
	payload, err := json.Marshal(Delivery{sequence, persistent, message})
	if err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM chat_live_deliveries WHERE scope = $1 AND channel_key = $2
		AND (sequence <= $3 - $4::bigint OR expires_at <= statement_timestamp())`,
		channel.Scope, channel.Key, sequence, retainedChatDeliveries); err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO chat_live_deliveries (scope, channel_key, sequence, sender_id, payload, recipients)
		VALUES ($1, $2, $3, $4, $5, $6::varchar(26)[])`, channel.Scope, channel.Key, sequence, message.Sender, payload, recipients)
	return sequence, err
}

// Both recipient selection and combined presence reads use aliases p
// (presence), s (login) and a (account).
const activePresenceSQL = `
		JOIN auth_sessions s ON s.id = p.session_id AND s.scope = 'game' AND s.access_hash = p.access_hash AND s.revoked_at IS NULL
			AND s.access_expires > statement_timestamp()
		JOIN accounts a ON a.id = s.account_id AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		WHERE p.expires_at > statement_timestamp()
`

const partyPresenceSQL = `EXISTS (SELECT 1 FROM party_members m
	WHERE m.party_id = p.channel_key AND m.account_id = a.id AND m.member_instance = p.binding)`
const guildPresenceSQL = `EXISTS (SELECT 1 FROM guild_members m
	WHERE m.guild_id = p.channel_key AND m.account_id = a.id AND m.joined_at::text = p.binding)`
const directPresenceSQL = `EXISTS (SELECT 1 FROM friendships f WHERE f.first_id = split_part(p.channel_key, '/', 1)
			AND f.second_id = split_part(p.channel_key, '/', 2) AND a.id IN (f.first_id, f.second_id) AND f.created_at::text = p.binding
			AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id, b.target_id) IN ((f.first_id, f.second_id), (f.second_id, f.first_id))))`

// PresenceAuthoritySQL checks the combined assembly's mixed scope reads.
const PresenceAuthoritySQL = activePresenceSQL + `AND CASE p.channel_scope
		WHEN 'party' THEN ` + partyPresenceSQL + `
		WHEN 'guild' THEN ` + guildPresenceSQL + `
		WHEN 'direct' THEN ` + directPresenceSQL + `
		ELSE TRUE END
`

func channelPresenceAuthority(scope string) string {
	switch scope {
	case "party":
		return activePresenceSQL + "AND " + partyPresenceSQL
	case "guild":
		return activePresenceSQL + "AND " + guildPresenceSQL
	case "direct":
		return activePresenceSQL + "AND " + directPresenceSQL
	default:
		return activePresenceSQL
	}
}
