// Package tournaments coordinates entry, scheduling and settlement.
package tournaments

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/jobs"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
)

type PendingWins func(context.Context, *sql.Tx, tournaments.Instance) (bool, error)
type RecordPayout func(context.Context, *sql.Tx, tournaments.Instance, string) error

type Settlement struct {
	db           *sql.DB
	reads        tournaments.Repository
	pendingWins  PendingWins
	recordPayout RecordPayout
}

// NewSettlement accepts the game's durable result and payout integrations.
// The payout obligation is committed in the transaction that finalizes rank.
func NewSettlement(db *sql.DB, pendingWins PendingWins, recordPayout RecordPayout) (*Settlement, error) {
	if db == nil || pendingWins == nil || recordPayout == nil {
		return nil, errors.New("tournament settlement requires PostgreSQL, result fencing and payout recording")
	}
	return &Settlement{db: db, reads: tournaments.New(db), pendingWins: pendingWins, recordPayout: recordPayout}, nil
}

func (s *Settlement) Sweep(ctx context.Context) error {
	materialization := s.reads.MaterializeDueSeries(ctx)
	ids, err := s.reads.ClaimDueSettlements(ctx)
	if err != nil {
		return errors.Join(materialization, err)
	}
	for _, id := range ids {
		err = errors.Join(err, s.Settle(ctx, id))
	}
	return errors.Join(materialization, err, s.reads.EnqueueDueOpenings(ctx))
}

func (s *Settlement) Settle(ctx context.Context, id string) error {
	_, err := postgres.InTx(ctx, s.db, func(tx *sql.Tx) (struct{}, error) {
		t, err := tournaments.LockDueSettlementTx(ctx, tx, id)
		if err != nil || t.SettledAt != nil || t.CanceledAt != nil {
			return struct{}{}, err
		}
		if t.Scoring == tournaments.Wins {
			pending, err := s.pendingWins(ctx, tx, t)
			if err != nil || pending {
				return struct{}{}, err
			}
		}
		winner, err := tournaments.WinnerTx(ctx, tx, id)
		if err != nil {
			return struct{}{}, err
		}
		if winner != "" {
			if err := s.recordPayout(ctx, tx, t, winner); err != nil {
				return struct{}{}, err
			}
		}
		return struct{}{}, tournaments.CompleteSettlementTx(ctx, tx, t, winner)
	})
	return err
}

func (s *Settlement) Run(ctx context.Context, logger *slog.Logger) {
	jobs.Periodic(ctx, 2*time.Second, time.Second, nil, func(work context.Context) {
		if err := s.Sweep(work); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, "Tournament settlement delayed", "error", err)
		}
	})
}
