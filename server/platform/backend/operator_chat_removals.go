package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const operatorChatRemovalLimit = 100

type operatorChatRemovalInput struct {
	Scope   string     `json:"scope"`
	Channel string     `json:"channel"`
	IDs     []string   `json:"ids,omitempty"`
	From    *time.Time `json:"from,omitempty"`
	Before  *time.Time `json:"before,omitempty"`
	Reason  string     `json:"reason"`
}

type operatorChatRemovalReceipt struct {
	Removed int  `json:"removed"`
	More    bool `json:"more"`
}

func (a *API) registerOperatorChatRemovalRoutes() {
	a.operator("POST /v1/admin/chat/removals", "chat.delete", func(w http.ResponseWriter, r *http.Request, actor Identity) error {
		var input operatorChatRemovalInput
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		receipt, err := a.store.removeOperatorChat(r.Context(), actor, r.Header.Get("Idempotency-Key"), input)
		return Respond(w, receipt, err)
	})
}

func prepareOperatorChatRemoval(input *operatorChatRemovalInput) ([]int64, error) {
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" || !utf8.ValidString(input.Reason) ||
		utf8.RuneCountInString(input.Reason) > 160 || strings.ContainsRune(input.Reason, '\x00') {
		return nil, ErrInvalid
	}
	if input.IDs == nil {
		if input.From == nil || input.Before == nil {
			return nil, ErrInvalid
		}
		from, before := input.From.UTC(), input.Before.UTC()
		if !from.Before(before) || from.Year() < 1 || before.Year() > 9999 ||
			!from.Equal(from.Truncate(time.Microsecond)) || !before.Equal(before.Truncate(time.Microsecond)) {
			return nil, ErrInvalid
		}
		input.From, input.Before = &from, &before
		return nil, nil
	}
	if input.From != nil || input.Before != nil || len(input.IDs) == 0 || len(input.IDs) > operatorChatRemovalLimit {
		return nil, ErrInvalid
	}
	ids := make([]int64, len(input.IDs))
	for i, raw := range input.IDs {
		id, err := parseOperatorChatMessageID(raw)
		if err != nil {
			return nil, err
		}
		ids[i] = id
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	input.IDs = make([]string, len(ids))
	for i, id := range ids {
		input.IDs[i] = strconv.FormatInt(id, 10)
	}
	return ids, nil
}

func (s *Store) removeOperatorChat(ctx context.Context, actor Identity, requestKey string,
	input operatorChatRemovalInput) (operatorChatRemovalReceipt, error) {
	var empty operatorChatRemovalReceipt
	if !ValidKey(requestKey, 96) {
		return empty, ErrInvalid
	}
	channel, err := parseOperatorChatChannel(input.Scope, input.Channel)
	if err != nil {
		return empty, err
	}
	input.Scope, input.Channel = channel.scope, channel.key
	ids, err := prepareOperatorChatRemoval(&input)
	if err != nil {
		return empty, err
	}
	encoded, err := json.Marshal(input)
	if err != nil {
		return empty, err
	}
	digest := sha256.Sum256(encoded)
	permissions := []string{"chat.delete"}
	action := "remove_chat_batch"
	if input.From != nil {
		permissions = append(permissions, "chat.purge")
		action = "purge_chat_range"
	}
	if channel.scope == "direct" {
		permissions = append(permissions, "chat.private")
	}
	return InTx(ctx, s, func(tx *sql.Tx) (operatorChatRemovalReceipt, error) {
		if err := requireOperatorChatPermissions(ctx, tx, actor, permissions...); err != nil {
			return empty, err
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO operator_chat_removal_receipts (actor_id, request_key, payload_hash)
			VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, actor.ID, requestKey, digest[:])
		if err != nil {
			return empty, err
		}
		inserted, err := result.RowsAffected()
		if err != nil {
			return empty, err
		}
		if inserted == 0 {
			var priorHash []byte
			var prior operatorChatRemovalReceipt
			if err := tx.QueryRowContext(ctx, `SELECT payload_hash, removed, more FROM operator_chat_removal_receipts
				WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey).Scan(&priorHash, &prior.Removed, &prior.More); err != nil {
				return empty, err
			}
			if !bytes.Equal(digest[:], priorHash) {
				return empty, ErrConflict
			}
			return prior, nil
		}
		// Serialize overlapping operator requests for one channel. Use a distinct
		// lock from live_topics, since player edits acquire the message row first.
		topic := chatTopic(channel)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "operator-removal:"+topic); err != nil {
			return empty, err
		}
		receipt, err := applyOperatorChatRemoval(ctx, tx, channel, input, ids)
		if err != nil {
			return empty, err
		}
		if receipt.Removed > 0 {
			if err := markLive(ctx, tx, topic); err != nil {
				return empty, err
			}
		}
		if err := writeCompletedAudit(ctx, tx, actor.ID, action, topic, struct {
			operatorChatRemovalInput
			operatorChatRemovalReceipt
			RequestKey string `json:"request_key"`
		}{input, receipt, requestKey}); err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE operator_chat_removal_receipts SET removed = $3, more = $4
			WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey, receipt.Removed, receipt.More)
		return receipt, err
	})
}

func applyOperatorChatRemoval(ctx context.Context, tx *sql.Tx, channel chatChannel,
	input operatorChatRemovalInput, ids []int64) (operatorChatRemovalReceipt, error) {
	var receipt operatorChatRemovalReceipt
	if input.From != nil {
		// Inspect one extra active row to report another batch without scanning
		// the entire time range. Timestamp order ensures deterministic cutoff.
		err := tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
			SELECT id, created_at FROM chat_messages WHERE scope = $1 AND channel_key = $2
				AND removed_at IS NULL AND created_at >= $3 AND created_at < $4
			ORDER BY created_at, id LIMIT $5 FOR UPDATE
		), removed AS (
			UPDATE chat_messages SET removed_at = statement_timestamp() WHERE id IN (
				SELECT id FROM candidates ORDER BY created_at, id LIMIT $6
			) RETURNING id
		)
		SELECT (SELECT COUNT(*) FROM removed), (SELECT COUNT(*) FROM candidates) > $6`,
			channel.scope, channel.key, *input.From, *input.Before, operatorChatRemovalLimit+1, operatorChatRemovalLimit).
			Scan(&receipt.Removed, &receipt.More)
		return receipt, err
	}
	var matched int
	err := tx.QueryRowContext(ctx, `WITH candidates AS MATERIALIZED (
		SELECT id FROM chat_messages WHERE scope = $1 AND channel_key = $2 AND id = ANY($3::bigint[])
		ORDER BY id FOR UPDATE
	), removed AS (
		UPDATE chat_messages SET removed_at = statement_timestamp()
		WHERE id IN (SELECT id FROM candidates) AND removed_at IS NULL RETURNING id
	)
	SELECT (SELECT COUNT(*) FROM removed), (SELECT COUNT(*) FROM candidates)`, channel.scope, channel.key, ids).
		Scan(&receipt.Removed, &matched)
	if err == nil && matched != len(ids) {
		return operatorChatRemovalReceipt{}, ErrNotFound
	}
	return receipt, err
}
