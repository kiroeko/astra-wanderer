package chat

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/realtime/topics"
)

const RemovalLimit = 100

type RemovalReceipt struct {
	Removed int  `json:"removed"`
	More    bool `json:"more"`
}

// RemoveBatchTx applies an authorized moderation batch and advances the
// modified channel's revision in the same transaction.
func RemoveBatchTx(ctx context.Context, tx *sql.Tx, channel Channel, ids []int64, from, before *time.Time) (RemovalReceipt, error) {
	if (from == nil) != (before == nil) || from == nil && (len(ids) == 0 || len(ids) > RemovalLimit) ||
		from != nil && (len(ids) != 0 || !from.Before(*before)) {
		return RemovalReceipt{}, ErrInvalid
	}
	result, err := removeBatch(ctx, tx, channel, ids, from, before)
	if err != nil || result.Removed == 0 {
		return result, err
	}
	return result, topics.Advance(ctx, tx, HistoryTopic(channel.Scope, channel.Key))
}

func removeBatch(ctx context.Context, tx *sql.Tx, channel Channel, ids []int64, from, before *time.Time) (RemovalReceipt, error) {
	var receipt RemovalReceipt
	if from != nil {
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
			channel.Scope, channel.Key, *from, *before, RemovalLimit+1, RemovalLimit).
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
	SELECT (SELECT COUNT(*) FROM removed), (SELECT COUNT(*) FROM candidates)`, channel.Scope, channel.Key, ids).
		Scan(&receipt.Removed, &matched)
	if err == nil && matched != len(ids) {
		return RemovalReceipt{}, ErrNotFound
	}
	return receipt, err
}
