package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

const rewardIntentFormat = 1

type rewardIntent struct {
	FormatVersion uint32     `json:"format_version"`
	Data          RoomReward `json:"data"`
}

func (s *Store) stageRoomReward(ctx context.Context, result RoomReward) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: result})
	if err != nil {
		return err
	}
	key := result.ID
	digest := sha256.Sum256(encoded)
	canonical, err := json.Marshal(result)
	if err != nil {
		return err
	}
	resultHash := sha256.Sum256(canonical)
	_, err = InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		if err := registerRoomRewardResult(ctx, tx, result, resultHash); err != nil {
			return struct{}{}, err
		}
		var receipt []byte
		var paid bool
		if err := tx.QueryRowContext(ctx, `SELECT digest, committed_at IS NOT NULL FROM room_reward_results WHERE id = $1`, key).
			Scan(&receipt, &paid); err != nil {
			return struct{}{}, err
		}
		if !bytes.Equal(receipt, resultHash[:]) {
			return struct{}{}, ErrConflict
		}
		if paid {
			_, err := tx.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1 AND payload_hash = $2`, key, digest[:])
			return struct{}{}, err
		}
		// After locking the outbox key, recheck the payout so a concurrent
		// delivery does not leave a new copy of an already completed job.
		_, err := tx.ExecContext(ctx, `INSERT INTO reward_outbox (result_id, mode_key, count_win, occurred_at, payload, payload_hash)
			VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (result_id) DO UPDATE SET result_id = EXCLUDED.result_id`,
			key, result.Mode, result.CountWin, result.OccurredAt, string(encoded), digest[:])
		if err != nil {
			return struct{}{}, err
		}
		var staged []byte
		if err := tx.QueryRowContext(ctx, `SELECT o.payload_hash, b.committed_at IS NOT NULL FROM reward_outbox o
			JOIN room_reward_results b ON b.id = o.result_id WHERE o.result_id = $1`, key).Scan(&staged, &paid); err != nil {
			return struct{}{}, err
		}
		if !bytes.Equal(staged, digest[:]) {
			return struct{}{}, ErrConflict
		}
		if paid {
			_, err = tx.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1`, key)
		}
		return struct{}{}, err
	})
	return err
}

type pendingReward struct {
	key  string
	data []byte
	hash []byte
}

func (s *Store) dueRewards(ctx context.Context) ([]pendingReward, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT result_id, payload, payload_hash FROM reward_outbox WHERE retry_at <= statement_timestamp()
		ORDER BY retry_at, result_id LIMIT 32`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]pendingReward, 0, 32)
	for rows.Next() {
		var item pendingReward
		if err := rows.Scan(&item.key, &item.data, &item.hash); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) deliverReward(ctx context.Context, item pendingReward) error {
	var envelope rewardIntent
	if err := json.Unmarshal(item.data, &envelope); err != nil {
		return err
	}
	if envelope.FormatVersion != rewardIntentFormat || envelope.Data.ID != item.key {
		return ErrInvalid
	}
	// PostgreSQL JSONB can reorder object keys. Hash the original canonical shape.
	canonical, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(canonical)
	if !bytes.Equal(item.hash, digest[:]) {
		return ErrConflict
	}
	if err := s.ApplyRoomReward(ctx, envelope.Data); err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1 AND payload_hash = $2`, item.key, item.hash)
	return err
}

// Several hosts may read the same job. The receipt serializes payout and makes
// a retry safe after either worker commits it or loses its connection.
func (s *Store) settlePendingRewards(ctx context.Context) error {
	var failures []error
	for ctx.Err() == nil {
		items, err := s.dueRewards(ctx)
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		for _, item := range items {
			if ctx.Err() != nil {
				break
			}
			if err := s.deliverReward(ctx, item); err != nil {
				_, pauseErr := s.db.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = statement_timestamp() + INTERVAL '15 seconds'
					WHERE result_id = $1 AND payload_hash = $2`, item.key, item.hash)
				failures = append(failures, fmt.Errorf("settle %s: %w", item.key, errors.Join(err, pauseErr)))
				if pauseErr != nil {
					return errors.Join(failures...)
				}
			}
		}
		if len(items) < 32 {
			break
		}
	}
	return errors.Join(append(failures, ctx.Err())...)
}
