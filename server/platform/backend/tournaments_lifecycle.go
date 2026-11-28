package backend

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"
)

type TournamentLifecyclePhase string

const (
	TournamentOpened TournamentLifecyclePhase = "open"
	TournamentEnded  TournamentLifecyclePhase = "end"
)

var errCanceledTournamentDelivery = errors.New("tournament canceled before lifecycle delivery committed")

type TournamentFinalResult struct {
	Winner       string
	EntrantCount uint64
	SettledAt    time.Time
}

type TournamentLifecycleEvent struct {
	TournamentID string
	SeriesID     string
	ListenerKey  string
	OperationID  string
	Phase        TournamentLifecyclePhase
	Boundary     time.Time
	Schedule     TournamentSchedule
	Series       *TournamentSeries
	NextStartsAt *time.Time
	Final        *TournamentFinalResult
}

// TopEntries reads final rankings using the transaction supplied to the end callback.
func (e TournamentLifecycleEvent) TopEntries(ctx context.Context, tx *sql.Tx, limit int) ([]TournamentRank, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	if e.Phase != TournamentEnded {
		return nil, ErrConflict
	}
	return tournamentRanks(ctx, tx, e.TournamentID, e.Schedule.MaxAttempts, limit)
}

// RegisterTournamentLifecycleListener registers a stable name for future
// tournament boundaries on all series and one-off instances. Host restarts
// keep the first registration time and all pending deliveries.
func (s *Store) RegisterTournamentLifecycleListener(ctx context.Context, key string) error {
	if !ValidKey(key, 64) {
		return ErrInvalid
	}
	_, err := s.db.ExecContext(ctx, `INSERT INTO tournament_lifecycle_listeners (listener_key, registered_at)
		VALUES ($1, statement_timestamp()) ON CONFLICT (listener_key) DO NOTHING`, key)
	return err
}

func enqueueTournamentPhase(ctx context.Context, tx *sql.Tx, tournament string, phase TournamentLifecyclePhase, boundary time.Time) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO tournament_lifecycle_deliveries (tournament_id, listener_key, phase, next_at)
		SELECT $1, listener_key, $2, $3 FROM tournament_lifecycle_listeners WHERE registered_at <= $3`, tournament, phase, boundary)
	return err
}

// The caller holds the tournament row lock. A settled instance must have its
// opening tasks in the queue before any listener can observe its end task.
func enqueueTournamentOpening(ctx context.Context, tx *sql.Tx, tournament string, starts time.Time) error {
	result, err := tx.ExecContext(ctx, `UPDATE tournaments SET open_event_queued = TRUE
		WHERE id = $1 AND open_event_queued = FALSE AND canceled_at IS NULL`, tournament)
	if err != nil {
		return err
	}
	changed, err := result.RowsAffected()
	if err != nil || changed == 0 {
		return err
	}
	return enqueueTournamentPhase(ctx, tx, tournament, TournamentOpened, starts)
}

func (s *Store) enqueueDueTournamentOpenings(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id FROM tournaments WHERE open_event_queued = FALSE
		AND canceled_at IS NULL AND starts_at <= statement_timestamp()
		ORDER BY starts_at, id LIMIT 16`)
	if err != nil {
		return err
	}
	ids, err := readTournamentIDs(rows)
	if err != nil {
		return err
	}
	var result error
	for _, id := range ids {
		_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
			var starts time.Time
			err := tx.QueryRowContext(ctx, `SELECT starts_at FROM tournaments WHERE id = $1 AND open_event_queued = FALSE
				AND canceled_at IS NULL AND starts_at <= statement_timestamp() FOR UPDATE SKIP LOCKED`, id).Scan(&starts)
			if IsMissing(err) {
				return struct{}{}, nil
			}
			if err != nil {
				return struct{}{}, err
			}
			return struct{}{}, enqueueTournamentOpening(ctx, tx, id, starts)
		})
		result = errors.Join(result, err)
		if ctx.Err() != nil {
			return errors.Join(result, ctx.Err())
		}
	}
	return result
}

// TournamentLifecycleHandler commits SQL effects and its delivery receipt in
// the transaction owned by the dispatcher. It must respect cancellation and
// may be invoked again if a previous transaction did not commit.
type TournamentLifecycleHandler func(context.Context, *sql.Tx, TournamentLifecycleEvent) error

type TournamentLifecycleDispatcher struct {
	store    *Store
	handlers map[string]TournamentLifecycleHandler
	keys     []string
}

// NewTournamentLifecycleDispatcher binds each registered listener to trusted
// Go code. Two hosts using the same key must run the same handler.
func NewTournamentLifecycleDispatcher(store *Store, handlers map[string]TournamentLifecycleHandler) (*TournamentLifecycleDispatcher, error) {
	if store == nil || len(handlers) == 0 || len(handlers) > 64 {
		return nil, ErrInvalid
	}
	d := &TournamentLifecycleDispatcher{store: store, handlers: maps.Clone(handlers), keys: make([]string, 0, len(handlers))}
	for key, handler := range handlers {
		if !ValidKey(key, 64) || handler == nil {
			return nil, ErrInvalid
		}
		d.keys = append(d.keys, key)
	}
	return d, nil
}

type tournamentLifecycleJob struct {
	tournament string
	listener   string
	phase      TournamentLifecyclePhase
}

func (j tournamentLifecycleJob) event(t Tournament) (TournamentLifecycleEvent, error) {
	digest := sha256.Sum256([]byte(j.tournament + "\x00" + j.listener + "\x00" + string(j.phase)))
	event := TournamentLifecycleEvent{TournamentID: t.ID, SeriesID: t.SeriesID, ListenerKey: j.listener,
		OperationID: hex.EncodeToString(digest[:]), Phase: j.phase, Boundary: t.StartsAt, Schedule: t.TournamentSchedule}
	if j.phase == TournamentEnded {
		if t.SettledAt == nil {
			return TournamentLifecycleEvent{}, ErrConflict
		}
		event.Boundary = t.EndsAt
		event.Final = &TournamentFinalResult{Winner: t.Winner, EntrantCount: t.EntrantCount, SettledAt: *t.SettledAt}
	}
	return event, nil
}

func loadTournamentLifecycleSeries(ctx context.Context, tx *sql.Tx, event *TournamentLifecycleEvent) error {
	if event.SeriesID == "" {
		return nil
	}
	series, err := scanTournamentSeries(tx.QueryRowContext(ctx, `SELECT `+tournamentSeriesColumns+`
		FROM tournament_series WHERE id = $1`, event.SeriesID))
	if err != nil {
		return err
	}
	event.Series = &series.TournamentSeries
	next, err := series.nextAfter(event.Schedule.StartsAt)
	if err == nil && series.hasOccurrence(next) {
		event.NextStartsAt = &next
	}
	return err
}

func (d *TournamentLifecycleDispatcher) due(ctx context.Context, limit int) ([]tournamentLifecycleJob, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT d.tournament_id, d.listener_key, d.phase
		FROM tournament_lifecycle_deliveries d
		JOIN tournaments t ON t.id = d.tournament_id AND t.canceled_at IS NULL
		WHERE d.listener_key = ANY($1::text[]) AND d.completed_at IS NULL
		AND d.next_at <= statement_timestamp() AND (d.phase = 'open' OR NOT EXISTS (
			SELECT 1 FROM tournament_lifecycle_deliveries opening WHERE opening.tournament_id = d.tournament_id
			AND opening.listener_key = d.listener_key AND opening.phase = 'open' AND opening.completed_at IS NULL))
		ORDER BY d.next_at, d.tournament_id, CASE WHEN d.phase = 'open' THEN 0 ELSE 1 END, d.listener_key LIMIT $2`, d.keys, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var jobs []tournamentLifecycleJob
	for rows.Next() {
		var job tournamentLifecycleJob
		if err := rows.Scan(&job.tournament, &job.listener, &job.phase); err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// Dispatch attempts at most limit deliveries. A bad listener does not stop
// another listener from handling the same round.
func (d *TournamentLifecycleDispatcher) Dispatch(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 100 {
		return 0, ErrInvalid
	}
	jobs, err := d.due(ctx, limit)
	if err != nil {
		return 0, err
	}
	var result error
	completed := 0
	for _, job := range jobs {
		delivered, err := d.dispatchOne(ctx, job)
		if delivered {
			completed++
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("tournament %s %s listener %s: %w", job.tournament, job.phase, job.listener, err))
		}
		if ctx.Err() != nil {
			return completed, errors.Join(result, ctx.Err())
		}
	}
	return completed, result
}

func (d *TournamentLifecycleDispatcher) dispatchOne(ctx context.Context, job tournamentLifecycleJob) (bool, error) {
	work, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var callbackFailed bool
	delivered, err := InTx(work, d.store, func(tx *sql.Tx) (bool, error) {
		// Lock only the delivery receipt. Gameplay can still record scores or
		// admit players while an opening callback writes its own SQL effects.
		lock := tx.QueryRowContext(work, `SELECT tournament_id FROM tournament_lifecycle_deliveries
			WHERE tournament_id = $1 AND listener_key = $2 AND phase = $3 AND completed_at IS NULL
			AND next_at <= statement_timestamp() FOR UPDATE SKIP LOCKED`, job.tournament, job.listener, job.phase)
		var id string
		if err := lock.Scan(&id); err != nil {
			if IsMissing(err) {
				return false, nil
			}
			return false, err
		}
		instance, err := scanTournament(tx.QueryRowContext(work, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, id))
		if err != nil || instance.CanceledAt != nil {
			return false, err
		}
		event, err := job.event(instance)
		if err != nil {
			return false, err
		}
		if err := loadTournamentLifecycleSeries(work, tx, &event); err != nil {
			return false, err
		}
		if err := invokeTournamentLifecycle(work, tx, d.handlers[job.listener], event); err != nil {
			callbackFailed = true
			return false, err
		}
		// Fence only the commit. If cancellation committed during the
		// callback, roll back its SQL effects and leave its receipt unfinished.
		// Once the shared fence is held, this transaction commits before
		// cancellation can update the instance. A row lock here could
		// deadlock a settlement waiting for the callback's economy locks.
		if err := lockTournamentCancellation(work, tx, id, true); err != nil {
			return false, err
		}
		var canceled bool
		if err := tx.QueryRowContext(work, `SELECT canceled_at IS NOT NULL FROM tournaments WHERE id = $1`,
			id).Scan(&canceled); err != nil {
			return false, err
		}
		if canceled {
			return false, errCanceledTournamentDelivery
		}
		_, err = tx.ExecContext(work, `UPDATE tournament_lifecycle_deliveries SET completed_at = statement_timestamp()
			WHERE tournament_id = $1 AND listener_key = $2 AND phase = $3`, id, job.listener, job.phase)
		return err == nil, err
	})
	if errors.Is(err, errCanceledTournamentDelivery) {
		return false, nil
	}
	if callbackFailed && ctx.Err() == nil {
		_, retryErr := d.store.db.ExecContext(ctx, `UPDATE tournament_lifecycle_deliveries SET next_at = statement_timestamp() + INTERVAL '5 seconds'
			WHERE tournament_id = $1 AND listener_key = $2 AND phase = $3 AND completed_at IS NULL AND next_at <= statement_timestamp()
			AND EXISTS (SELECT 1 FROM tournaments WHERE id = $1 AND canceled_at IS NULL)`,
			job.tournament, job.listener, job.phase)
		err = errors.Join(err, retryErr)
	}
	return delivered, err
}

func invokeTournamentLifecycle(ctx context.Context, tx *sql.Tx, handler TournamentLifecycleHandler, event TournamentLifecycleEvent) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("tournament lifecycle callback panicked")
		}
	}()
	if err := handler(ctx, tx, event); err != nil {
		return err
	}
	return ctx.Err()
}

// Run polls immediately, then every second until the host shuts down.
func (d *TournamentLifecycleDispatcher) Run(ctx context.Context, logger *slog.Logger) {
	if logger == nil {
		logger = slog.Default()
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		work, cancel := context.WithTimeout(ctx, 2*time.Second)
		_, err := d.Dispatch(work, 32)
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("Tournament lifecycle processing delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
