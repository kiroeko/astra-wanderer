package backend

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
)

const rewardIntentFormat = 1

type rewardIntent struct {
	FormatVersion uint32  `json:"format_version"`
	Data          Victory `json:"data"`
}

func (s *Store) stageVictory(ctx context.Context, result Victory) error {
	result, err := result.normalized()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: result})
	if err != nil {
		return err
	}
	key := result.key()
	digest := sha256.Sum256(encoded)
	_, err = s.db.ExecContext(ctx, `INSERT INTO reward_outbox (result_id, mode_key, occurred_at, payload, payload_hash)
		VALUES (?, ?, ?, ?, ?)`, key, result.Mode, result.OccurredAt, string(encoded), digest[:])
	if !errors.Is(duplicateRecord(err), ErrConflict) {
		return err
	}
	var previous []byte
	err = s.db.QueryRowContext(ctx, `SELECT payload_hash FROM reward_outbox WHERE result_id = ?`, key).Scan(&previous)
	if isMissing(err) {
		// Another worker may have completed and removed it after the insert.
		// The receipt verifies that the existing payout was the same.
		return s.AwardVictory(ctx, result)
	}
	if err != nil {
		return err
	}
	if !bytes.Equal(previous, digest[:]) {
		return ErrConflict
	}
	return nil
}

type pendingReward struct {
	key  string
	data []byte
	hash []byte
}

func (s *Store) dueRewards(ctx context.Context) ([]pendingReward, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT result_id, payload, payload_hash FROM reward_outbox WHERE retry_at <= UTC_TIMESTAMP(6)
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
	if envelope.FormatVersion != rewardIntentFormat || envelope.Data.key() != item.key {
		return ErrInvalid
	}
	if err := s.AwardVictory(ctx, envelope.Data); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = ? AND payload_hash = ?`, item.key, item.hash)
	return err
}

// Several hosts may read the same job. The receipt serializes payout and makes
// a retry safe after either worker commits it or loses its connection.
func (s *Store) settlePendingVictories(ctx context.Context) error {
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
				_, pauseErr := s.db.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = UTC_TIMESTAMP(6) + INTERVAL 15 SECOND
					WHERE result_id = ? AND payload_hash = ?`, item.key, item.hash)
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
