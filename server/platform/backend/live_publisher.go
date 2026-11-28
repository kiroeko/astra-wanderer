package backend

import (
	"context"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
)

// PostgreSQL advisory locks are scoped to the current database. This key is
// separate from the schema lock. Its session owns LISTEN and releases the key
// automatically when the connection ends.
const (
	livePublisherLockKey    = int64(0x41737472614c6976)
	liveNotificationChannel = "astra_live_v1"
	livePublisherName       = "astra-live-publisher"
	livePublishTimeout      = 250 * time.Millisecond
	livePublishCooldown     = time.Second
)

func validLiveTopic(topic string) bool {
	if len(topic) == 0 || len(topic) > 200 {
		return false
	}
	for i := 0; i < len(topic); i++ {
		if topic[i] < '!' || topic[i] > '~' {
			return false
		}
	}
	return true
}

// RunLivePublisher forwards committed topic wakeups from one elected PostgreSQL
// connection. It stops when ctx or the Store closes. publish must honor its
// deadline. Durable revisions, not the wakeup stream, provide catch-up.
func (s *Store) RunLivePublisher(ctx context.Context, publish func(context.Context, string) error, logger *slog.Logger) {
	if publish == nil {
		return
	}
	if logger == nil {
		logger = slog.Default()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.livePublisherContext, cancel)
	defer stop()

	config := s.livePublisherConfig.Copy()
	config.RuntimeParams["application_name"] = livePublisherName
	const minimum, maximum = 250 * time.Millisecond, 5 * time.Second
	backoff := minimum
	for ctx.Err() == nil {
		started := time.Now()
		err := runLivePublisherSession(ctx, config, publish, logger)
		if ctx.Err() != nil {
			return
		}
		// Transport errors may include connection configuration. Keep
		// diagnostics to a fixed message and an optional server code.
		logger.Warn("PostgreSQL live publisher reconnecting", "sqlstate", SQLState(err))
		if time.Since(started) >= maximum {
			backoff = minimum
		}
		if !waitLivePublisher(ctx, backoff) {
			return
		}
		backoff = min(maximum, backoff*2)
	}
}

func runLivePublisherSession(ctx context.Context, config *pgx.ConnConfig, publish func(context.Context, string) error, logger *slog.Logger) error {
	connect, finishConnect := context.WithTimeout(ctx, 3*time.Second)
	conn, err := pgx.ConnectConfig(connect, config)
	finishConnect()
	if err != nil {
		return err
	}
	defer func() {
		cleanup, finish := context.WithTimeout(context.Background(), time.Second)
		defer finish()
		_ = conn.Close(cleanup)
	}()

	for {
		var leader bool
		probe, finish := context.WithTimeout(ctx, 2*time.Second)
		err := conn.QueryRow(probe, "SELECT pg_try_advisory_lock($1)", livePublisherLockKey).Scan(&leader)
		finish()
		if err != nil {
			return err
		}
		if leader {
			break
		}
		if !waitLivePublisher(ctx, 500*time.Millisecond) {
			return ctx.Err()
		}
	}

	listen, finishListen := context.WithTimeout(ctx, 2*time.Second)
	_, err = conn.Exec(listen, "LISTEN "+liveNotificationChannel)
	finishListen()
	if err != nil {
		return err
	}
	var retryPublishAt, lastPublishWarning time.Time
	for ctx.Err() == nil {
		idle, finish := context.WithTimeout(ctx, 30*time.Second)
		notification, err := conn.WaitForNotification(idle)
		idleExpired := idle.Err() == context.DeadlineExceeded
		finish()
		if err != nil {
			if !idleExpired || ctx.Err() != nil {
				return err
			}
			probe, finish := context.WithTimeout(ctx, 2*time.Second)
			err := conn.Ping(probe)
			finish()
			if err != nil {
				return err
			}
		}
		if notification == nil || notification.Channel != liveNotificationChannel || !validLiveTopic(notification.Payload) ||
			time.Now().Before(retryPublishAt) {
			continue
		}
		work, finishPublish := context.WithTimeout(ctx, livePublishTimeout)
		err = publish(work, notification.Payload)
		finishPublish()
		if err != nil && ctx.Err() == nil {
			// Keep draining PostgreSQL notifications during an outage.
			// Durable revisions cover the wakeups skipped here.
			now := time.Now()
			retryPublishAt = now.Add(livePublishCooldown)
			if now.Sub(lastPublishWarning) >= 5*time.Second {
				logger.Warn("Live wakeup publish failed")
				lastPublishWarning = now
			}
		}
	}
	return ctx.Err()
}

func waitLivePublisher(ctx context.Context, delay time.Duration) bool {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
