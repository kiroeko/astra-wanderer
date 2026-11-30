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

	"github.com/kiroeko/astra-wanderer/server/platform/application/settlement"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
)

const rewardIntentFormat = 1

var (
	errRewardIntentUnreadable = errors.New("reward intent could not be verified")
	errRewardAssetCapacity    = settlement.ErrAssetCapacity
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
	result, err := result.Normalize()
	if err != nil {
		return err
	}
	encoded, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: &result})
	if err != nil {
		return err
	}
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
		return struct{}{}, results.StageRoomRewardTx(ctx, tx, result.ResultKey(), resultHash, results.RewardJob{
			ID: result.ID, Mode: result.Mode, CountWin: result.CountWin,
			OccurredAt: result.OccurredAt, Payload: encoded, PayloadHash: digest,
		})
	})
	return err
}

func (s *Store) deliverReward(ctx context.Context, item results.RewardClaim) error {
	var envelope rewardIntent
	if err := json.Unmarshal(item.Payload, &envelope); err != nil {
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
	if !bytes.Equal(item.PayloadHash, digest[:]) {
		return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrConflict)
	}
	if envelope.Data != nil {
		if envelope.Data.ID != item.ID {
			return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrInvalid)
		}
		err = s.ApplyRoomReward(ctx, *envelope.Data)
	} else {
		if tournamentRewardKey(envelope.Championship.Tournament) != item.ID {
			return fmt.Errorf("%w: %w", errRewardIntentUnreadable, ErrInvalid)
		}
		err = s.deliverTournamentPayout(ctx, *envelope.Championship)
	}
	if err != nil {
		return err
	}
	return results.RemoveRewardJob(ctx, s.db, item.ID, item.PayloadHash)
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

// The claim distributes work and the result receipt serializes payout. The
// receipt keeps a retry safe after commit or a lost response.
func (s *Store) settlePendingRewards(ctx context.Context) error {
	var failures []error
	for ctx.Err() == nil {
		item, err := results.ClaimRewardJob(ctx, s.db)
		if IsMissing(err) {
			break
		}
		if err != nil {
			return errors.Join(append(failures, err)...)
		}
		if err := s.deliverReward(ctx, item); err != nil {
			code, blocked, delay := rewardFailure(err)
			pauseErr := results.RecordRewardFailure(ctx, s.db, item, code, blocked, delay)
			failures = append(failures, fmt.Errorf("settle %s: %w", item.ID, errors.Join(err, pauseErr)))
			if pauseErr != nil {
				break
			}
		}
	}
	return errors.Join(append(failures, ctx.Err())...)
}
