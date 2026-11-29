package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
)

const (
	chatDeliveryEvent = "messages"
)

type chatDeliveryMode string

const (
	chatPersistent chatDeliveryMode = "persistent"
	chatTemporary  chatDeliveryMode = "temporary"
)

type ChatDelivery = chat.Delivery

type ChatLiveSendReceipt struct {
	Persistent bool   `json:"persistent"`
	MessageID  uint64 `json:"message_id,omitempty"`
	Sequence   uint64 `json:"sequence,omitempty"`
}

type chatDeliveryReader struct {
	user                      Identity
	owner, character, binding string
	cursor                    uint64
}

func chatDeliveryTopic(channel chatChannel) string {
	return chat.DeliveryTopic(channel.scope, channel.key)
}

func (s *Store) readChatDeliveries(ctx context.Context, key chatPresenceKey, reader *chatDeliveryReader) ([]ChatDelivery, error) {
	channel := chatChannel{scope: key.scope, key: key.channel}
	var cursor uint64
	var encoded []byte
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE((SELECT revision::bigint FROM live_topics WHERE topic = $5), 0),
		COALESCE((SELECT jsonb_agg(e.payload ORDER BY e.sequence) FROM chat_live_deliveries e
			WHERE e.scope = $1 AND e.channel_key = $2 AND e.sequence > $6 AND e.expires_at > statement_timestamp()
			AND p.owner_id = ANY(e.recipients)
			AND NOT EXISTS (SELECT 1 FROM account_blocks b WHERE (b.blocker_id, b.target_id) IN ((a.id, e.sender_id), (e.sender_id, a.id)))), '[]'::jsonb)
		FROM chat_channel_presence p`+chat.PresenceAuthoritySQL+`
		AND p.channel_scope = $1 AND p.channel_key = $2 AND p.session_id = $3 AND p.owner_id = $4 AND p.delivery <> ''
		AND ($1 <> 'room' OR p.binding = $7)`, key.scope, key.channel, reader.user.SessionID, reader.owner,
		chatDeliveryTopic(channel), reader.cursor, reader.binding).Scan(&cursor, &encoded)
	if IsMissing(err) {
		return nil, ErrForbidden
	}
	if err != nil {
		return nil, err
	}
	var messages []ChatDelivery
	if err := json.Unmarshal(encoded, &messages); err != nil {
		return nil, err
	}
	reader.cursor = cursor
	return messages, nil
}

func (s *Store) sendJoinedChat(ctx context.Context, user Identity, channel chatChannel, access [32]byte,
	owner, binding, request, text string) (ChatMessage, ChatLiveSendReceipt, error) {
	text, err := chat.NormalizeText(text)
	if err != nil || !ValidKey(request, 96) {
		return ChatMessage{}, ChatLiveSendReceipt{}, ErrInvalid
	}
	type response struct {
		message ChatMessage
		receipt ChatLiveSendReceipt
	}
	sent, err := InTx(ctx, s, func(tx *sql.Tx) (response, error) {
		if err := lockChatWriter(ctx, tx, user.ID, channel); err != nil {
			return response{}, err
		}
		if err := lockAccessSession(ctx, tx, user, access); err != nil {
			return response{}, err
		}
		if channel.scope == "party" {
			var member string
			err := tx.QueryRowContext(ctx, `SELECT member_instance FROM party_members WHERE party_id = $1 AND account_id = $2 FOR SHARE`,
				channel.key, user.ID).Scan(&member)
			if IsMissing(err) {
				return response{}, ErrForbidden
			}
			if err != nil {
				return response{}, err
			}
		}
		var mode chatDeliveryMode
		err := tx.QueryRowContext(ctx, `SELECT p.delivery FROM chat_channel_presence p`+chat.PresenceAuthoritySQL+`
			AND p.channel_scope = $1 AND p.channel_key = $2 AND p.session_id = $3 AND p.owner_id = $4
			AND p.access_hash = $5 AND ($1 <> 'room' OR p.binding = $6)
			FOR SHARE OF p`, channel.scope, channel.key, user.SessionID, owner, access[:], binding).Scan(&mode)
		if IsMissing(err) {
			return response{}, ErrForbidden
		}
		if err != nil {
			return response{}, err
		}
		switch mode {
		case chatPersistent:
			message, err := postPersistentChat(ctx, tx, user, channel, request, text)
			return response{message, ChatLiveSendReceipt{Persistent: true, MessageID: message.ID}}, err
		case chatTemporary:
			message, sequence, err := chat.PublishTemporaryTx(ctx, tx, channel.destination(), user.ID, user.DisplayName, owner, request, text)
			return response{message, ChatLiveSendReceipt{Sequence: sequence}}, chatError(err)
		default:
			return response{}, ErrForbidden
		}
	})
	return sent.message, sent.receipt, err
}

func (s *Store) pruneChatLive(ctx context.Context) error {
	_, messages := s.db.ExecContext(ctx, `DELETE FROM chat_live_deliveries WHERE (scope, channel_key, sequence) IN (
		SELECT scope, channel_key, sequence FROM chat_live_deliveries WHERE expires_at <= statement_timestamp()
		ORDER BY expires_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	_, receipts := s.db.ExecContext(ctx, `DELETE FROM chat_temporary_receipts WHERE (sender_id, request_key) IN (
		SELECT sender_id, request_key FROM chat_temporary_receipts WHERE created_at <= statement_timestamp() - INTERVAL '1 minute'
		ORDER BY created_at LIMIT 4096 FOR UPDATE SKIP LOCKED)`)
	return errors.Join(messages, receipts)
}

func (a *API) postJoinedChat(w http.ResponseWriter, r *http.Request, user Identity) error {
	if r.PathValue("scope") == "room" {
		if forwarded, err := a.RouteRoom(w, r, r.PathValue("channel")); forwarded || err != nil {
			return err
		}
	}
	channel, err := parseChatChannel(r.PathValue("scope"), r.PathValue("channel"), user.ID)
	if err != nil {
		return err
	}
	var input struct {
		SubscriptionID string `json:"subscription_id"`
		Body           string `json:"body"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	if len(input.SubscriptionID) != 26 || !ValidKey(input.SubscriptionID, 26) {
		return ErrInvalid
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	target := ChatTargetHookInput{Scope: channel.scope, Channel: r.PathValue("channel")}
	var receipt ChatLiveSendReceipt
	_, err = runGameREST(a, r, user, "chat.send", ChatMessageHookInput{target, input.Body},
		func(ctx context.Context, projected ChatMessageHookInput) (ChatMessage, error) {
			if projected.ChatTargetHookInput != target {
				return ChatMessage{}, ErrInvalid
			}
			var binding string
			if channel.scope == "room" {
				value, err := a.roomChatPresence(ctx, user.ID, channel.key, r.URL.Query().Get("character_id"))
				if err != nil {
					return ChatMessage{}, err
				}
				binding = value
			}
			message, sent, err := a.store.sendJoinedChat(ctx, user, channel, access, input.SubscriptionID, binding,
				r.Header.Get("Idempotency-Key"), projected.Body)
			receipt = sent
			return message, err
		})
	return Respond(w, receipt, err)
}

func writeChatDeliveries(w http.ResponseWriter, writer *http.ResponseController, messages []ChatDelivery) bool {
	if len(messages) == 0 {
		return true
	}
	payload, err := json.Marshal(struct {
		Messages []ChatDelivery `json:"messages"`
	}{messages})
	return err == nil && writeLiveJSON(w, writer, chatDeliveryEvent, payload)
}

func (a *API) refreshChatDeliveries(ctx context.Context, key chatPresenceKey, reader *chatDeliveryReader) ([]ChatDelivery, error) {
	ctx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	if key.scope == "room" {
		binding, err := a.roomChatPresence(ctx, reader.user.ID, key.channel, reader.character)
		if err != nil {
			return nil, err
		}
		if binding != reader.binding {
			return nil, ErrForbidden
		}
	}
	return a.store.readChatDeliveries(ctx, key, reader)
}
