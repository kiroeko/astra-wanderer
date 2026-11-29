package chat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/chat"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type RemovalInput struct {
	Scope   string     `json:"scope"`
	Channel string     `json:"channel"`
	IDs     []string   `json:"ids,omitempty"`
	From    *time.Time `json:"from,omitempty"`
	Before  *time.Time `json:"before,omitempty"`
	Reason  string     `json:"reason"`
}

type RemovalReceipt = chat.RemovalReceipt

func prepareOperatorChatRemoval(input *RemovalInput) ([]int64, error) {
	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" || !utf8.ValidString(input.Reason) ||
		utf8.RuneCountInString(input.Reason) > 160 || strings.ContainsRune(input.Reason, '\x00') {
		return nil, chat.ErrInvalid
	}
	if input.IDs == nil {
		if input.From == nil || input.Before == nil {
			return nil, chat.ErrInvalid
		}
		from, before := input.From.UTC(), input.Before.UTC()
		if !from.Before(before) || from.Year() < 1 || before.Year() > 9999 ||
			!from.Equal(from.Truncate(time.Microsecond)) || !before.Equal(before.Truncate(time.Microsecond)) {
			return nil, chat.ErrInvalid
		}
		input.From, input.Before = &from, &before
		return nil, nil
	}
	if input.From != nil || input.Before != nil || len(input.IDs) == 0 || len(input.IDs) > chat.RemovalLimit {
		return nil, chat.ErrInvalid
	}
	ids := make([]int64, len(input.IDs))
	for i, raw := range input.IDs {
		id, err := parseMessageID(raw)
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

func (s *Moderation) Remove(ctx context.Context, actor identity.Identity, requestKey string,
	input RemovalInput) (RemovalReceipt, error) {
	var empty RemovalReceipt
	if !keys.Valid(requestKey, 96) {
		return empty, chat.ErrInvalid
	}
	channel, err := chat.OperatorChannel(input.Scope, input.Channel)
	if err != nil {
		return empty, err
	}
	input.Scope, input.Channel = channel.Scope, channel.Key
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
	if channel.Scope == "direct" {
		permissions = append(permissions, "chat.private")
	}
	return postgres.InTx(ctx, s.db, func(tx *sql.Tx) (RemovalReceipt, error) {
		if err := staff.RequireTx(ctx, tx, actor, permissions...); err != nil {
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
			var prior RemovalReceipt
			if err := tx.QueryRowContext(ctx, `SELECT payload_hash, removed, more FROM operator_chat_removal_receipts
				WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey).Scan(&priorHash, &prior.Removed, &prior.More); err != nil {
				return empty, err
			}
			if !bytes.Equal(digest[:], priorHash) {
				return empty, chat.ErrConflict
			}
			return prior, nil
		}
		// Serialize overlapping operator requests for one channel. Use a distinct
		// lock from live_topics, since player edits acquire the message row first.
		topic := chat.HistoryTopic(channel.Scope, channel.Key)
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, "operator-removal:"+topic); err != nil {
			return empty, err
		}
		receipt, err := chat.RemoveBatchTx(ctx, tx, channel, ids, input.From, input.Before)
		if err != nil {
			return empty, err
		}
		if err := staff.WriteCompletedAuditTx(ctx, tx, actor.ID, action, topic, struct {
			RemovalInput
			RemovalReceipt
			RequestKey string `json:"request_key"`
		}{input, receipt, requestKey}); err != nil {
			return empty, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE operator_chat_removal_receipts SET removed = $3, more = $4
			WHERE actor_id = $1 AND request_key = $2`, actor.ID, requestKey, receipt.Removed, receipt.More)
		return receipt, err
	})
}

func parseMessageID(raw string) (int64, error) {
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 1 || strconv.FormatInt(id, 10) != raw {
		return 0, chat.ErrInvalid
	}
	return id, nil
}
