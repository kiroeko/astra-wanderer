package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresLiveWakeTriggersCommitAndThrottlePresence(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	listener, err := pgx.ConnectConfig(ctx, store.livePublisherConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close(ctx)
	if _, err := listener.Exec(ctx, "LISTEN "+liveNotificationChannel); err != nil {
		t.Fatal(err)
	}
	expect := func(want string) {
		t.Helper()
		read, done := context.WithTimeout(ctx, 2*time.Second)
		defer done()
		n, err := listener.WaitForNotification(read)
		if err != nil || n == nil || n.Channel != liveNotificationChannel || n.Payload != want {
			t.Fatalf("want %q live notification, got %+v: %v", want, n, err)
		}
	}
	quiet := func() {
		t.Helper()
		read, done := context.WithTimeout(ctx, 70*time.Millisecond)
		defer done()
		if n, err := listener.WaitForNotification(read); n != nil || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unexpected PostgreSQL wakeup: %+v, %v", n, err)
		}
	}
	first, second := "bulk:"+rand.Text(), "bulk:"+rand.Text()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO live_topics (topic) VALUES ($1), ($2)", first, second); err != nil {
		t.Fatal(err)
	}
	if err := markLive(ctx, tx, first); err != nil {
		t.Fatal(err)
	}
	quiet()
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var got []string
	for range 2 {
		read, done := context.WithTimeout(ctx, 2*time.Second)
		n, err := listener.WaitForNotification(read)
		done()
		if err != nil || n == nil || n.Channel != liveNotificationChannel {
			t.Fatalf("missing committed bulk wakeup: %+v, %v", n, err)
		}
		got = append(got, n.Payload)
	}
	slices.Sort(got)
	want := []string{first, second}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("bulk wakeups %v, want %v", got, want)
	}
	// PostgreSQL folds repeated identical channel/payload pairs in one commit.
	quiet()

	rolledBack := errors.New("rollback wakeup")
	_, err = InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, errors.Join(markLive(ctx, tx, first), rolledBack)
	})
	if !errors.Is(err, rolledBack) {
		t.Fatal(err)
	}
	quiet()
	var revision uint64
	if err := store.db.QueryRowContext(ctx, "SELECT revision FROM live_topics WHERE topic = $1", first).Scan(&revision); err != nil || revision != 2 {
		t.Fatalf("rolled-back topic revision: %d, %v", revision, err)
	}
	for _, invalid := range []string{"", "a b", "a\nb", "aé", strings.Repeat("x", 201)} {
		if _, err := store.db.ExecContext(ctx, "INSERT INTO live_topics (topic) VALUES ($1)", invalid); err == nil {
			t.Fatalf("accepted invalid topic %q", invalid)
		}
	}

	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Presence awake", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Presence peer", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	password := rand.Text()
	target, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Presence subscribed", Password: password}, Player)
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Login(ctx, target.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("INSERT INTO account_presence (session_id, account_id, expires_at) VALUES ($1, $2, statement_timestamp()+interval '5 minutes')",
		session.SessionID, target.ID)
	expect("presence")
	exec("UPDATE account_presence SET expires_at = statement_timestamp()+interval '10 minutes' WHERE session_id = $1", session.SessionID)
	quiet()
	exec("UPDATE account_presence SET expires_at = statement_timestamp()-interval '1 minute' WHERE session_id = $1", session.SessionID)
	expect("presence")
	exec("UPDATE account_presence SET expires_at = statement_timestamp()+interval '5 minutes' WHERE session_id = $1", session.SessionID)
	expect("presence")
	exec("INSERT INTO presence_statuses (session_id, status_text) VALUES ($1, 'online')", session.SessionID)
	expect("presence")
	exec("UPDATE presence_statuses SET status_text = status_text WHERE session_id = $1", session.SessionID)
	quiet()
	exec("UPDATE presence_statuses SET status_text = 'in lobby' WHERE session_id = $1", session.SessionID)
	expect("presence")
	exec("UPDATE presence_statuses SET updated_at = updated_at + interval '1 second' WHERE session_id = $1", session.SessionID)
	expect("presence")
	exec("INSERT INTO presence_follows (session_id, watcher_id, target_id) VALUES ($1, $2, $3)", session.SessionID, target.ID, account.ID)
	expect("presence")
	exec("UPDATE presence_follows SET target_id = target_id WHERE session_id = $1", session.SessionID)
	quiet()
	exec("UPDATE presence_follows SET target_id = $1 WHERE session_id = $2", other.ID, session.SessionID)
	expect("presence")
	exec("DELETE FROM presence_follows WHERE session_id = $1", session.SessionID)
	expect("presence")
	exec("DELETE FROM account_presence WHERE session_id = $1", session.SessionID)
	expect("presence") // The cascaded status notification folds into the same transaction.
	quiet()
}

func TestPostgresLivePublisherElectsOneAndTakesOver(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	type delivery struct {
		host  int
		topic string
	}
	items := make(chan delivery, 24)
	failed := make(chan struct{}, 1)
	start := func(store *Store, host int) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			store.RunLivePublisher(ctx, func(ctx context.Context, topic string) error {
				deadline, ok := ctx.Deadline()
				if !ok || time.Until(deadline) > livePublishTimeout {
					return errors.New("unbounded publish callback")
				}
				if strings.HasPrefix(topic, "timeout:") {
					<-ctx.Done()
					failed <- struct{}{}
					return ctx.Err()
				}
				select {
				case items <- delivery{host, topic}:
					return nil
				case <-ctx.Done():
					return ctx.Err()
				}
			}, logger)
		}()
		return done
	}
	predicate := func(query string) bool {
		t.Helper()
		var ok bool
		if err := second.db.QueryRowContext(ctx, query, livePublisherName).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	await := func(want func() bool, description string) {
		t.Helper()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for !want() {
			select {
			case <-ticker.C:
			case <-ctx.Done():
				t.Fatalf("waiting for %s: %v", description, ctx.Err())
			}
		}
	}
	listening := func() int {
		t.Helper()
		var pid int
		if err := second.db.QueryRowContext(ctx, "SELECT COALESCE(MIN(pid), 0) FROM pg_stat_activity "+
			"WHERE datname=current_database() AND application_name=$1 AND query=$2 AND state='idle'",
			livePublisherName, "LISTEN "+liveNotificationChannel).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid
	}
	quiet := func() {
		t.Helper()
		select {
		case item := <-items:
			t.Fatalf("unexpected forwarded topic: %+v", item)
		case <-time.After(100 * time.Millisecond):
		}
	}
	send := func(host int) {
		t.Helper()
		topic := "publisher:" + rand.Text()
		if err := markLive(ctx, second.db, topic); err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-items:
			if got != (delivery{host, topic}) {
				t.Fatalf("elected host did not forward its topic: %+v", got)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		quiet()
	}

	firstDone := start(first, 1)
	await(func() bool { return listening() != 0 }, "first LISTEN")
	firstPID := listening()
	send(1)
	timedOut := "timeout:" + rand.Text()
	if err := markLive(ctx, second.db, timedOut); err != nil {
		t.Fatal(err)
	}
	select {
	case <-failed:
	case <-ctx.Done():
		t.Fatal("publish timeout fixture never reached its callback")
	}
	select {
	case <-time.After(livePublishCooldown + 100*time.Millisecond):
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	send(1)
	var revision uint64
	if err := second.db.QueryRowContext(ctx, "SELECT revision FROM live_topics WHERE topic = $1", timedOut).Scan(&revision); err != nil || revision != 1 {
		t.Fatalf("failed wakeup damaged its authoritative revision: %d, %v", revision, err)
	}
	if _, err := second.db.ExecContext(ctx, "SELECT pg_notify($1, $2)", liveNotificationChannel, "invalid topic\n"); err != nil {
		t.Fatal(err)
	}
	quiet()
	if _, err := second.db.ExecContext(ctx, "SELECT pg_terminate_backend($1)", firstPID); err != nil {
		t.Fatal(err)
	}
	await(func() bool {
		pid := listening()
		return pid != 0 && pid != firstPID
	}, "reconnected LISTEN")
	send(1)

	secondDone := start(second, 2)
	await(func() bool {
		return predicate("SELECT COUNT(*)=2 FROM pg_stat_activity WHERE datname=current_database() AND application_name=$1")
	}, "second dedicated session in standby")
	send(1)
	leaderPID := listening()
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-firstDone:
	case <-ctx.Done():
		t.Fatal("closing the store did not stop its publisher")
	}
	await(func() bool {
		pid := listening()
		return pid != 0 && pid != leaderPID
	}, "second host to take over LISTEN")
	send(2)
	cancel()
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("canceled publisher did not release its dedicated connection")
	}
}
