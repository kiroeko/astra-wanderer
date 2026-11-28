package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"time"
)

const (
	chatPresenceRenew = 8 * time.Second
	chatPresenceLease = 3 * chatPresenceRenew
)

type chatPresenceMember struct {
	ID          string `json:"id"`
	AccountID   string `json:"account_id"`
	DisplayName string `json:"display_name"`
}

type chatPresenceKey struct{ scope, channel string }

func presenceKey(channel chatChannel) chatPresenceKey {
	return chatPresenceKey{channel.scope, channel.key}
}

func (k chatPresenceKey) topic() string { return "chat-members:" + k.scope + ":" + k.channel }

func chatPresenceTopic(channel chatChannel) string { return presenceKey(channel).topic() }

type chatPresenceSlot struct {
	member           chatPresenceMember
	owner, character string
	binding          string
	hidden           bool
}

type chatPresenceRoster struct {
	sessions map[string]chatPresenceSlot
	members  []chatPresenceMember
}

// chatPresenceAuthority uses aliases p (presence), s (login) and a (account).
const chatPresenceAuthority = `
		JOIN auth_sessions s ON s.id = p.session_id AND s.scope = 'game' AND s.access_hash = p.access_hash AND s.revoked_at IS NULL
			AND s.access_expires > statement_timestamp()
		JOIN accounts a ON a.id = s.account_id AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
		WHERE p.expires_at > statement_timestamp() AND CASE p.channel_scope
		WHEN 'party' THEN EXISTS (SELECT 1 FROM party_members m WHERE m.party_id = p.channel_key AND m.account_id = a.id AND m.member_instance = p.binding)
		WHEN 'guild' THEN EXISTS (SELECT 1 FROM guild_members m WHERE m.guild_id = p.channel_key AND m.account_id = a.id AND m.joined_at::text = p.binding)
		WHEN 'direct' THEN EXISTS (SELECT 1 FROM friendships f WHERE f.first_id = split_part(p.channel_key, '/', 1)
			AND f.second_id = split_part(p.channel_key, '/', 2) AND a.id IN (f.first_id, f.second_id) AND f.created_at::text = p.binding
			AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id, b.target_id) IN ((f.first_id, f.second_id), (f.second_id, f.first_id))))
		ELSE TRUE END
`

func (a *API) chatPresenceBinding(ctx context.Context, account, character string, channel chatChannel) (string, error) {
	var query, binding string
	var args []any
	switch channel.scope {
	case "room":
		return a.roomChatPresence(ctx, account, channel.key, character)
	case "world":
		return "world", nil
	case "party":
		query = `SELECT member_instance FROM party_members WHERE party_id = $1 AND account_id = $2`
		args = []any{channel.key, account}
	case "guild":
		query = `SELECT joined_at::text FROM guild_members WHERE guild_id = $1 AND account_id = $2`
		args = []any{channel.key, account}
	case "direct":
		pair := orderedPair(account, channel.peer)
		query = `SELECT created_at::text FROM friendships WHERE first_id = $1 AND second_id = $2 AND NOT EXISTS (
			SELECT 1 FROM account_blocks WHERE (blocker_id, target_id) IN (($1, $2), ($2, $1)))`
		args = []any{pair.first, pair.second}
	default:
		return "", ErrInvalid
	}
	err := a.store.db.QueryRowContext(ctx, query, args...).Scan(&binding)
	if IsMissing(err) {
		return "", ErrForbidden
	}
	return binding, err
}

func (s *Store) joinChatPresence(ctx context.Context, key chatPresenceKey, user Identity, access [32]byte,
	owner, binding, character string, hidden bool, delivery chatDeliveryMode) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `INSERT INTO chat_channel_presence AS previous
			(channel_scope, channel_key, session_id, presence_id, owner_id, access_hash, binding, character_id, hidden, expires_at, delivery)
			SELECT $1, $2, session.id, $5, $6, $4, $7, $8, $9, statement_timestamp() + $10 * INTERVAL '1 second', $11
			FROM auth_sessions session JOIN accounts a ON a.id = session.account_id
			WHERE session.id = $3 AND session.access_hash = $4 AND session.scope = 'game' AND session.revoked_at IS NULL
			AND session.access_expires > statement_timestamp() AND a.deletion_requested_at IS NULL AND (a.banned_until IS NULL OR a.banned_until <= statement_timestamp())
			ON CONFLICT (channel_scope, channel_key, session_id) DO UPDATE SET
			presence_id = CASE WHEN previous.expires_at > statement_timestamp() AND previous.binding = EXCLUDED.binding
				AND previous.character_id = EXCLUDED.character_id THEN previous.presence_id ELSE EXCLUDED.presence_id END,
			owner_id = EXCLUDED.owner_id, access_hash = EXCLUDED.access_hash, binding = EXCLUDED.binding,
			character_id = EXCLUDED.character_id, hidden = EXCLUDED.hidden, expires_at = EXCLUDED.expires_at, delivery = EXCLUDED.delivery`,
			key.scope, key.channel, user.SessionID, access[:], rand.Text(), owner, binding, character, hidden, int(chatPresenceLease/time.Second), delivery)
		if err != nil {
			return struct{}{}, err
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			return struct{}{}, errors.Join(ErrUnauthorized, err)
		}
		return struct{}{}, markLive(ctx, tx, key.topic())
	})
	return err
}

func (s *Store) renewChatPresence(ctx context.Context, key chatPresenceKey, session, owner string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE chat_channel_presence p
		SET expires_at = statement_timestamp() + $5 * INTERVAL '1 second'
		FROM auth_sessions s WHERE p.channel_scope = $1 AND p.channel_key = $2 AND p.session_id = $3 AND p.owner_id = $4
		AND p.expires_at > statement_timestamp() AND s.id = p.session_id AND s.access_hash = p.access_hash
		AND s.revoked_at IS NULL AND s.access_expires > statement_timestamp()`,
		key.scope, key.channel, session, owner, int(chatPresenceLease/time.Second))
	if err != nil {
		return err
	}
	if changed, err := result.RowsAffected(); err != nil || changed == 0 {
		return errors.Join(ErrUnauthorized, err)
	}
	return nil
}

func (s *Store) leaveChatPresence(ctx context.Context, key chatPresenceKey, session, owner string) error {
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		result, err := tx.ExecContext(ctx, `DELETE FROM chat_channel_presence
			WHERE channel_scope = $1 AND channel_key = $2 AND session_id = $3 AND owner_id = $4`,
			key.scope, key.channel, session, owner)
		return struct{}{}, markLiveChange(ctx, tx, key.topic(), result, err)
	})
	return err
}

func (s *Store) pruneChatPresence(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM chat_channel_presence WHERE presence_id IN (
		SELECT presence_id FROM chat_channel_presence WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 1000 FOR UPDATE SKIP LOCKED)`)
	return err
}

// Apply authorization to every row, including watchers' own rows. This is one
// read per batch of channels, regardless of the local subscriber count.
func (s *Store) readChatPresence(ctx context.Context, keys []chatPresenceKey, rosters map[chatPresenceKey]*chatPresenceRoster) error {
	for batch := range slices.Chunk(keys, 128) {
		scopes, channels := make([]string, len(batch)), make([]string, len(batch))
		for i, key := range batch {
			scopes[i], channels[i] = key.scope, key.channel
		}
		if err := s.readChatPresenceBatch(ctx, scopes, channels, rosters); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) readChatPresenceBatch(ctx context.Context, scopes, channels []string, rosters map[chatPresenceKey]*chatPresenceRoster) error {
	rows, err := s.db.QueryContext(ctx, `SELECT p.channel_scope, p.channel_key, p.session_id, p.presence_id, a.id, a.display_name,
		p.owner_id, p.character_id, p.binding, p.hidden
		FROM unnest($1::text[], $2::text[]) AS wanted(scope, channel)
		JOIN chat_channel_presence p ON p.channel_scope = wanted.scope AND p.channel_key = wanted.channel`+chatPresenceAuthority, scopes, channels)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var key chatPresenceKey
		var session string
		var slot chatPresenceSlot
		if err := rows.Scan(&key.scope, &key.channel, &session, &slot.member.ID, &slot.member.AccountID, &slot.member.DisplayName,
			&slot.owner, &slot.character, &slot.binding, &slot.hidden); err != nil {
			return err
		}
		rosters[key].sessions[session] = slot
	}
	return rows.Err()
}
