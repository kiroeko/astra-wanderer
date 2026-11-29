package matchmaking

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"hash/fnv"
	"time"
)

// The shared gate protects admission, roster changes, and short state transitions.
const GlobalGate int64 = 0x41737472614d6174

func ModeGate(mode string) int64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(mode))
	return int64(0x4d00000000000000 | hash.Sum64()&0x00ffffffffffffff)
}

// Gate serializes a decision across hosts. A zero wait skips work if held,
// while a positive wait bounds how long the caller can wait for admission.
func (r Repository) Gate(ctx context.Context, key int64, waitFor time.Duration, work func() error) (outcome error) {
	acquire := ctx
	if waitFor > 0 {
		var cancel context.CancelFunc
		acquire, cancel = context.WithTimeout(ctx, waitFor)
		defer cancel()
	}
	conn, err := r.acquireGate(acquire, key, waitFor > 0)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return ErrBusy
		}
		return err
	}
	if conn == nil {
		return nil
	}
	defer conn.Close()
	defer func() {
		release, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		var freed bool
		if err := conn.QueryRowContext(release, `SELECT pg_advisory_unlock($1)`, key).Scan(&freed); err != nil || !freed {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			outcome = errors.Join(outcome, err, errors.New("release matchmaking lock"))
		}
	}()
	return work()
}

func (r Repository) acquireGate(ctx context.Context, key int64, wait bool) (*sql.Conn, error) {
	for {
		conn, err := r.db.Conn(ctx)
		if err != nil {
			return nil, err
		}
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, key).Scan(&locked); err != nil {
			// A lost reply can hide a successful acquisition.
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
			_ = conn.Close()
			return nil, err
		}
		if locked {
			return conn, nil
		}
		// Leave pooled connections available to the current lock holder.
		_ = conn.Close()
		if !wait {
			return nil, nil
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// LockAccountActivityTx serializes an account lifecycle operation against matching.
// Callers acquire this transaction lock before locking the account or characters.
func LockAccountActivityTx(ctx context.Context, tx *sql.Tx) error {
	// Queue briefly before taking any account locks. Repeated try-locks can
	// otherwise collide with the scheduler's periodic maintenance indefinitely.
	wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err := tx.ExecContext(wait, `SELECT pg_advisory_xact_lock($1)`, GlobalGate)
	if err != nil && errors.Is(wait.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return ErrBusy
	}
	return err
}

func tryLockRetiringModeTx(ctx context.Context, tx *sql.Tx, mode string) error {
	// Match placement may hold its mode gate while waiting for the shared
	// gate. Once we hold the shared gate, never wait for a mode gate.
	var acquired bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, ModeGate(mode)).Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return ErrBusy
	}
	return nil
}
