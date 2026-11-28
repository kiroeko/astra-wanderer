package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"time"
)

type ScoreboardReset struct {
	Board        Scoreboard
	ClosedWindow ScoreboardWindow
	NextWindow   ScoreboardWindow
}

// TopEntries reads the original ranked entries for settlement in the callback
// transaction. Historical moderation changes the published view separately.
func (r ScoreboardReset) TopEntries(ctx context.Context, tx *sql.Tx, limit int) ([]ScoreboardEntry, error) {
	if limit < 1 || limit > 100 {
		return nil, ErrInvalid
	}
	entries, err := readScoreboardEntries(ctx, tx, limit, `SELECT e.character_id, c.name, e.score, e.secondary_score,
		e.submissions, e.revision`+scoreboardEntrySource+`
		WHERE e.board_id = $1 AND e.window_id = $2 AND e.active ORDER BY `+
		scoreOrdering(r.Board.Order, false, "e.score", "e.secondary_score")+` LIMIT $3`, r.Board.ID, r.ClosedWindow.ID, limit)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		entries[i].Rank = uint64(i) + 1
	}
	return entries, nil
}

// ScoreboardResetHandler writes its effects through tx. The dispatcher commits
// them with the listener's checkpoint. The handler can run again after rollback.
// It must observe ctx and leave commit and rollback to the dispatcher.
type ScoreboardResetHandler func(ctx context.Context, tx *sql.Tx, reset ScoreboardReset) error

type ScoreboardResetDispatcher struct {
	store    *Store
	handlers map[string]ScoreboardResetHandler
	keys     []string
}

// NewScoreboardResetDispatcher binds stable listener keys to trusted handlers.
// Hosts sharing a binding must implement the same settlement for that key.
func NewScoreboardResetDispatcher(store *Store, handlers map[string]ScoreboardResetHandler) (*ScoreboardResetDispatcher, error) {
	if store == nil || len(handlers) < 1 || len(handlers) > 64 {
		return nil, ErrInvalid
	}
	d := &ScoreboardResetDispatcher{store: store, handlers: maps.Clone(handlers), keys: make([]string, 0, len(handlers))}
	for key, handler := range handlers {
		if !ValidKey(key, 64) || handler == nil {
			return nil, ErrInvalid
		}
		d.keys = append(d.keys, key)
	}
	return d, nil
}

// RegisterScoreboardResetListener subscribes a durable listener to the close
// of the current window and each subsequent window of a recurring board.
// Re-registering the same instance and key preserves its checkpoint.
func (s *Store) RegisterScoreboardResetListener(ctx context.Context, boardID, key string) error {
	if !validScoreboardID(boardID) || !ValidKey(key, 64) {
		return ErrInvalid
	}
	_, err := InTx(ctx, s, func(tx *sql.Tx) (struct{}, error) {
		board, err := scanScoreboard(tx.QueryRowContext(ctx, `SELECT `+scoreboardColumns+`
			FROM scoreboards WHERE id = $1 FOR SHARE`, boardID))
		if err != nil {
			return struct{}{}, err
		}
		clock, err := readScoreboardClock(ctx, tx, board)
		if err != nil {
			return struct{}{}, err
		}
		if clock.current == 0 {
			return struct{}{}, ErrInvalid
		}
		window, err := clock.window(clock.current)
		if err != nil {
			return struct{}{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO scoreboard_reset_listeners (board_id, listener_key, next_window_id, next_at)
			VALUES ($1, $2, $3, $4) ON CONFLICT (board_id, listener_key) DO NOTHING`, board.ID, key, window.ID, *window.EndsAt)
		return struct{}{}, err
	})
	return err
}

type resetListener struct{ board, key string }

// Dispatch attempts at most limit callbacks. Repeated passes can catch up
// missed windows without blocking the room or matchmaking maintenance loops.
func (d *ScoreboardResetDispatcher) Dispatch(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > 100 {
		return 0, ErrInvalid
	}
	completed, remaining := 0, limit
	var result error
	for remaining > 0 {
		listeners, err := d.due(ctx, remaining)
		if err != nil {
			return completed, errors.Join(result, err)
		}
		progress := false
		for _, listener := range listeners {
			remaining--
			settled, err := d.dispatchOne(ctx, listener)
			if err != nil {
				result = errors.Join(result, fmt.Errorf("scoreboard %s reset listener %s: %w", listener.board, listener.key, err))
			}
			if settled {
				completed++
				progress = true
			}
			if ctx.Err() != nil {
				return completed, errors.Join(result, ctx.Err())
			}
		}
		if !progress {
			break
		}
	}
	return completed, result
}

func (d *ScoreboardResetDispatcher) due(ctx context.Context, limit int) ([]resetListener, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT board_id, listener_key FROM scoreboard_reset_listeners
		WHERE listener_key = ANY($1::text[]) AND next_at <= statement_timestamp()
		ORDER BY next_at, board_id, listener_key LIMIT $2`, d.keys, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var listeners []resetListener
	for rows.Next() {
		var listener resetListener
		if err := rows.Scan(&listener.board, &listener.key); err != nil {
			return nil, err
		}
		listeners = append(listeners, listener)
	}
	return listeners, rows.Err()
}

func (d *ScoreboardResetDispatcher) dispatchOne(ctx context.Context, listener resetListener) (bool, error) {
	work, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	var failedWindow uint64
	settled, err := InTx(work, d.store, func(tx *sql.Tx) (bool, error) {
		// All score writers take a shared lock on this board before checking
		// the clock. Its exclusive lock fences writes accepted just before
		// the boundary, as well as other dispatchers and board deletion.
		board, err := scanScoreboard(tx.QueryRowContext(work, `SELECT `+scoreboardColumns+`
			FROM scoreboards WHERE id = $1 FOR UPDATE SKIP LOCKED`, listener.board))
		if errors.Is(err, ErrNotFound) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		var windowID uint64
		err = tx.QueryRowContext(work, `SELECT next_window_id FROM scoreboard_reset_listeners
			WHERE board_id = $1 AND listener_key = $2 AND next_at <= statement_timestamp() FOR UPDATE`,
			listener.board, listener.key).Scan(&windowID)
		if IsMissing(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		clock, err := readScoreboardClock(work, tx, board)
		if err != nil {
			return false, err
		}
		if windowID >= clock.current {
			return false, nil
		}
		closed, err := clock.window(windowID)
		if err != nil {
			return false, err
		}
		nextID := windowID + 1
		if board.ResetCron != "" {
			nextID = calendarWindowID(*closed.EndsAt)
		}
		next, err := clock.window(nextID)
		if err != nil {
			return false, err
		}
		event := ScoreboardReset{Board: board, ClosedWindow: closed, NextWindow: next}
		if err := invokeScoreboardReset(work, tx, d.handlers[listener.key], event); err != nil {
			failedWindow = windowID
			return false, err
		}
		_, err = tx.ExecContext(work, `UPDATE scoreboard_reset_listeners SET next_window_id = $1, next_at = $2
			WHERE board_id = $3 AND listener_key = $4`, nextID, *next.EndsAt, listener.board, listener.key)
		return err == nil, err
	})
	if failedWindow != 0 && ctx.Err() == nil {
		// Pace a failed listener. Condition on its checkpoint so a peer
		// succeeding after the rollback keeps its newly advanced deadline.
		_, retryErr := d.store.db.ExecContext(ctx, `UPDATE scoreboard_reset_listeners
			SET next_at = statement_timestamp() + INTERVAL '5 seconds'
			WHERE board_id = $1 AND listener_key = $2 AND next_window_id = $3 AND next_at <= statement_timestamp()`,
			listener.board, listener.key, failedWindow)
		err = errors.Join(err, retryErr)
	}
	return settled, err
}

func invokeScoreboardReset(ctx context.Context, tx *sql.Tx, handler ScoreboardResetHandler, event ScoreboardReset) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("scoreboard reset callback panicked")
		}
	}()
	if err := handler(ctx, tx, event); err != nil {
		return err
	}
	return ctx.Err()
}

// Run polls immediately and then once a second until the host shuts down.
func (d *ScoreboardResetDispatcher) Run(ctx context.Context, logger *slog.Logger) {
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
			logger.Warn("Scoreboard reset processing delayed", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
