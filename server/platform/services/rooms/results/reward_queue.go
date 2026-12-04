package results

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

type RewardJob struct {
	ID, Mode    string
	CountWin    bool
	OccurredAt  time.Time
	Payload     json.RawMessage
	PayloadHash [32]byte
}

// StageRoomRewardTx records an obligation alongside the authority checkpoint.
// Its result digest stays stable when a host or a delivery claim is replaced.
func StageRoomRewardTx(ctx context.Context, tx *sql.Tx, key RewardResultKey, digest [32]byte, job RewardJob) error {
	if job.ID != key.ID || job.Mode != key.Mode {
		return postgres.ErrInvalid
	}
	if _, err := registerReward(ctx, tx, key, digest); err != nil {
		return err
	}
	paid, err := readRewardStatus(ctx, tx, key.ID, digest)
	if err != nil {
		return err
	}
	if paid {
		return RemoveRewardJob(ctx, tx, key.ID, job.PayloadHash[:])
	}
	// Recheck after taking the queue row so a concurrent delivery does not
	// leave a new copy of a completed job.
	if _, err := tx.ExecContext(ctx, `INSERT INTO reward_outbox (result_id, mode_key, count_win, occurred_at, payload, payload_hash)
		VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT (result_id) DO UPDATE SET result_id = EXCLUDED.result_id`,
		job.ID, job.Mode, job.CountWin, job.OccurredAt, job.Payload, job.PayloadHash[:]); err != nil {
		return err
	}
	var staged []byte
	if err := tx.QueryRowContext(ctx, `SELECT o.payload_hash, b.committed_at IS NOT NULL FROM reward_outbox o
		JOIN room_reward_results b ON b.id = o.result_id WHERE o.result_id = $1`, key.ID).Scan(&staged, &paid); err != nil {
		return err
	}
	if !bytes.Equal(staged, job.PayloadHash[:]) {
		return postgres.ErrConflict
	}
	if paid {
		return RemoveRewardJob(ctx, tx, key.ID, job.PayloadHash[:])
	}
	return nil
}

func StageTournamentRewardTx(ctx context.Context, tx *sql.Tx, tournament string, job RewardJob) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO reward_outbox (result_id, mode_key, tournament_id, count_win, occurred_at, payload, payload_hash, retry_at)
		VALUES ($1, $2, $3, FALSE, $4, $5, $6, statement_timestamp())`,
		job.ID, job.Mode, tournament, job.OccurredAt, job.Payload, job.PayloadHash[:])
	return err
}

func PendingWinsTx(ctx context.Context, tx *sql.Tx, mode string, startsAt, endsAt time.Time) (bool, error) {
	var pending bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM reward_outbox o
		LEFT JOIN room_reward_results r ON r.id = o.result_id WHERE o.mode_key = $1 AND o.count_win = TRUE
		AND o.occurred_at >= $2 AND o.occurred_at < $3 AND r.committed_at IS NULL)`, mode, startsAt, endsAt).Scan(&pending)
	return pending, err
}

type RewardClaim struct {
	ID           string
	Payload      []byte
	PayloadHash  []byte
	Attempts     int64
	ClaimedUntil time.Time
}

func ClaimRewardJob(ctx context.Context, db *sql.DB) (RewardClaim, error) {
	var claim RewardClaim
	// Claim at most one job so a slow delivery leaves the other jobs due.
	err := db.QueryRowContext(ctx, `WITH candidate AS (
		SELECT result_id FROM reward_outbox WHERE blocked_at IS NULL AND retry_at <= statement_timestamp()
		ORDER BY retry_at, result_id LIMIT 1 FOR UPDATE SKIP LOCKED
	) UPDATE reward_outbox o SET retry_at = statement_timestamp() + INTERVAL '15 seconds',
		attempt_count = o.attempt_count + 1, attempted_at = statement_timestamp()
		FROM candidate WHERE o.result_id = candidate.result_id
		RETURNING o.result_id, o.payload, o.payload_hash, o.attempt_count, o.retry_at`).
		Scan(&claim.ID, &claim.Payload, &claim.PayloadHash, &claim.Attempts, &claim.ClaimedUntil)
	return claim, err
}

type queueWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func RemoveRewardJob(ctx context.Context, writer queueWriter, id string, hash []byte) error {
	_, err := writer.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1 AND payload_hash = $2`, id, hash)
	return err
}

func RecordRewardFailure(ctx context.Context, db *sql.DB, claim RewardClaim, code string, blocked bool, delay time.Duration) error {
	_, err := db.ExecContext(ctx, `UPDATE reward_outbox SET failure_code = $1,
		blocked_at = CASE WHEN $2 THEN statement_timestamp() END,
		retry_at = statement_timestamp() + $3::bigint * INTERVAL '1 second'
		WHERE result_id = $4 AND payload_hash = $5 AND attempt_count = $6 AND retry_at = $7`,
		code, blocked, int64(delay/time.Second), claim.ID, claim.PayloadHash, claim.Attempts, claim.ClaimedUntil)
	return err
}

// RetryRewardJobTx only requeues a failed job whose result is still due.
// The audit receipt is owned by the operator use case.
func RetryRewardJobTx(ctx context.Context, tx *sql.Tx, id string, tournamentPaid func(string) (bool, error)) (bool, error) {
	var tournament sql.NullString
	err := tx.QueryRowContext(ctx, `SELECT tournament_id FROM reward_outbox WHERE result_id = $1 AND attempt_count > 0 FOR UPDATE`, id).Scan(&tournament)
	if postgres.IsMissing(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if tournament.Valid {
		if tournamentPaid == nil {
			return false, postgres.ErrInvalid
		}
		paid, err := tournamentPaid(tournament.String)
		if err != nil || paid {
			return false, err
		}
	} else {
		var paid bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM room_reward_results WHERE id = $1 AND committed_at IS NOT NULL)`, id).Scan(&paid); err != nil || paid {
			return false, err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = statement_timestamp(), blocked_at = NULL WHERE result_id = $1`, id)
	return err == nil, err
}
