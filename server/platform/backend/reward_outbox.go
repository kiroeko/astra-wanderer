package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

const rewardIntentFormat = 1

var (
	errRewardIntentUnreadable = errors.New("reward intent could not be verified")
	errRewardAssetCapacity    = errors.New("reward exceeds asset capacity")
)

type rewardIntent struct {
	FormatVersion uint32                  `json:"format_version"`
	Data          *RoomReward             `json:"data,omitempty"`
	Championship  *tournamentPayoutIntent `json:"championship,omitempty"`
}

func (s *Store) stageRoomReward(ctx context.Context, result RoomReward) error {
	return s.stageRoomRewardWithCheckpoint(ctx, result, nil)
}

func (s *Store) stageRoomRewardWithCheckpoint(ctx context.Context, result RoomReward, checkpoint *roomRewardCheckpoint) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: &result})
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
		if checkpoint != nil {
			if err := checkpoint.write(ctx, tx, result.Mode); err != nil {
				return struct{}{}, err
			}
		}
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
	key          string
	data         []byte
	hash         []byte
	attempts     int64
	claimedUntil time.Time
}

func (s *Store) claimReward(ctx context.Context) (pendingReward, error) {
	var item pendingReward
	// Advance one job at a time so a stalled delivery leaves other jobs due.
	// A worker that loses its connection releases the claim after the delay.
	err := s.db.QueryRowContext(ctx, `WITH candidate AS (
		SELECT result_id FROM reward_outbox WHERE blocked_at IS NULL AND retry_at <= statement_timestamp()
		ORDER BY retry_at, result_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE reward_outbox o SET retry_at = statement_timestamp() + INTERVAL '15 seconds',
		attempt_count = o.attempt_count + 1, attempted_at = statement_timestamp()
		FROM candidate WHERE o.result_id = candidate.result_id
		RETURNING o.result_id, o.payload, o.payload_hash, o.attempt_count, o.retry_at`).
		Scan(&item.key, &item.data, &item.hash, &item.attempts, &item.claimedUntil)
	return item, err
}

func (s *Store) deliverReward(ctx context.Context, item pendingReward) error {
	var envelope rewardIntent
	if err := json.Unmarshal(item.data, &envelope); err != nil {
		return fmt.Errorf("%w: %w", errRewardIntentUnreadable, err)
	}
	if envelope.FormatVersion != rewardIntentFormat || (envelope.Data == nil) == (envelope.Championship == nil) {
		return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrInvalid)
	}
	// PostgreSQL JSONB can reorder object keys. Hash the original canonical shape.
	canonical, err := json.Marshal(envelope)
	if err != nil {
		return err
	}
	digest := sha256.Sum256(canonical)
	if !bytes.Equal(item.hash, digest[:]) {
		return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrConflict)
	}
	if envelope.Data != nil {
		if envelope.Data.ID != item.key {
			return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrInvalid)
		}
		err = s.ApplyRoomReward(ctx, *envelope.Data)
	} else {
		if tournamentRewardKey(envelope.Championship.Tournament) != item.key {
			return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrInvalid)
		}
		err = s.deliverTournamentPayout(ctx, *envelope.Championship)
	}
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1 AND payload_hash = $2`, item.key, item.hash)
	return err
}

func rewardFailure(err error) (code string, blocked bool, delay time.Duration) {
	switch {
	case errors.Is(err, errRewardIntentUnreadable), errors.Is(err, ErrInvalid):
		return "invalid_intent", true, 15 * time.Second
	case errors.Is(err, errRewardAssetCapacity):
		return "asset_capacity", false, 30 * time.Second
	case errors.Is(err, ErrConflict):
		return "result_conflict", true, 15 * time.Second
	case errors.Is(err, ErrNotFound):
		return "recipient_unavailable", false, 15 * time.Second
	default:
		return "delivery_failed", false, 15 * time.Second
	}
}

func (s *Store) recordRewardFailure(ctx context.Context, item pendingReward, err error) error {
	code, blocked, delay := rewardFailure(err)
	_, err = s.db.ExecContext(ctx, `UPDATE reward_outbox SET failure_code = $1,
		blocked_at = CASE WHEN $2 THEN statement_timestamp() END,
		retry_at = statement_timestamp() + $3::bigint * INTERVAL '1 second'
		WHERE result_id = $4 AND payload_hash = $5 AND attempt_count = $6 AND retry_at = $7`,
		code, blocked, int64(delay/time.Second), item.key, item.hash, item.attempts, item.claimedUntil)
	return err
}

// The claim distributes work and the result receipt serializes payout. The
// receipt keeps a retry safe after commit or a lost response.
func (s *Store) settlePendingRewards(ctx context.Context) error {
	var failures []error
	for ctx.Err() == nil {
		item, err := s.claimReward(ctx)
		if IsMissing(err) {
			break
		}
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := s.deliverReward(ctx, item); err != nil {
			pauseErr := s.recordRewardFailure(ctx, item, err)
			failures = append(failures, fmt.Errorf("settle %s: %w", item.key, errors.Join(err, pauseErr)))
			if pauseErr != nil {
				break
			}
		}
	}
	return errors.Join(append(failures, ctx.Err())...)
}
