package outbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openTestJournal(t *testing.T, path string, handler Handler, capacity int) *Journal {
	t.Helper()
	j, err := Open(path, map[string]Handler{"test.effect": handler}, 5*time.Second, capacity)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := j.Close(); err != nil {
			t.Error(err)
		}
	})
	return j
}

func TestBatchFailureIsolatedToItsMessage(t *testing.T) {
	ready, release := make(chan struct{}), make(chan struct{})
	var attempted, applied atomic.Int32
	handler := func(ctx context.Context, m Message) error {
		switch m.Key {
		case "gate":
			close(ready)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		case "invalid":
			return errors.New("permanently rejected")
		default:
			applied.Add(1)
			return nil
		}
	}
	j, err := Open(filepath.Join(t.TempDir(), "batch.db"), map[string]Handler{"test": handler}, time.Second, 8,
		BatchDelivery{Kind: "test", Handle: func(ctx context.Context, group []Message) error {
			attempted.Add(1)
			if len(group) != 3 {
				t.Errorf("attempted %d ready messages, want 3", len(group))
			}
			return errors.New("one invalid record in atomic batch")
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer j.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	submit := func(key, scope string) {
		if err := j.Submit(ctx, Message{Kind: "test", Version: 1, Key: key, Scope: scope}); err != nil {
			t.Fatal(err)
		}
	}
	submit("gate", "first")
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	submit("a", "healthy")
	submit("invalid", "poison")
	submit("b", "healthy")
	close(release)
	if err := j.WaitScope(ctx, "healthy"); err != nil {
		t.Fatal(err)
	}
	if attempted.Load() != 1 || applied.Load() != 2 || j.Stats().Pending != 1 {
		t.Fatalf("attempts=%d applied=%d stats=%+v", attempted.Load(), applied.Load(), j.Stats())
	}
}

func TestDurableAcceptanceAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker", "effects.db")
	started := make(chan struct{})
	handler := func(ctx context.Context, _ Message) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}
	j := openTestJournal(t, path, handler, 1)
	m := Message{Kind: "test.effect", Version: 3, Key: "shared/key", Scope: "a", Payload: []byte{0x00, 0xff, 0x10}}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := j.Submit(ctx, m); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := j.Submit(ctx, m); err != nil {
		t.Fatal(err)
	}
	changed := m
	changed.Payload = []byte("conflict")
	if err := j.Submit(ctx, changed); !errors.Is(err, ErrConflict) {
		t.Fatalf("key reuse: %v", err)
	}
	changed.Key = "other"
	if err := j.Submit(ctx, changed); !errors.Is(err, ErrFull) {
		t.Fatalf("capacity: %v", err)
	}
	if another, err := Open(path, map[string]Handler{"other": handler}, time.Second, 1); err == nil {
		another.Close()
		t.Fatal("second process could acquire live journal file")
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	if err := j.Submit(ctx, m); !errors.Is(err, ErrClosed) {
		t.Fatalf("closed submission: %v", err)
	}
	replayed := make(chan Message, 2)
	restored := openTestJournal(t, path, func(_ context.Context, next Message) error { replayed <- next; return nil }, 1)
	if err := restored.WaitScope(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-replayed:
		if got.Version != m.Version || got.Kind != m.Kind || got.Key != m.Key || got.Scope != m.Scope || !bytes.Equal(got.Payload, m.Payload) {
			t.Fatalf("payload changed across restart: %#v", got)
		}
	default:
		t.Fatal("durably accepted message did not replay")
	}
	if restored.Stats().Pending != 0 {
		t.Fatal("acknowledged message was retained")
	}
	if err := restored.Close(); err != nil {
		t.Fatal(err)
	}
	restored = openTestJournal(t, path, func(context.Context, Message) error { t.Error("acknowledged message replayed"); return nil }, 1)
	if restored.Stats().Pending != 0 {
		t.Fatal("removed message reappeared after reopen")
	}
}

func TestFailedDeliveryDoesNotStarveIndependentMessages(t *testing.T) {
	poison := errors.New("incompatible effect")
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var applied sync.Map
	j := openTestJournal(t, filepath.Join(t.TempDir(), "outbox.db"), func(ctx context.Context, m Message) error {
		if m.Key == "broken" {
			select {
			case started <- struct{}{}:
			default:
			}
			select {
			case <-release:
				return poison
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		if _, old := applied.LoadOrStore(m.Key, true); old {
			t.Errorf("unexpected duplicate delivery %s", m.Key)
		}
		return nil
	}, 128)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := j.Submit(ctx, Message{Kind: "test.effect", Version: 1, Key: "broken", Scope: "one"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// All concurrent acceptance calls must finish while the first handler is
	// still blocked. They use other scopes and do not require database access.
	const rooms = 64
	errs := make(chan error, rooms)
	start := make(chan struct{})
	for i := range rooms {
		go func() {
			<-start
			errs <- j.Submit(ctx, Message{Kind: "test.effect", Version: 1, Key: fmt.Sprint(i), Scope: "others"})
		}()
	}
	close(start)
	for range rooms {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if got := j.Stats().Pending; got != rooms+1 {
		t.Fatalf("accepted %d messages", got)
	}
	close(release)
	if err := j.WaitScope(ctx, "others"); err != nil {
		t.Fatal(err)
	}
	stats := j.Stats()
	if stats.Pending != 1 || stats.LastError == "" || stats.LastErrorAt.IsZero() {
		t.Fatalf("expected one rejected delivery: %+v", stats)
	}
	for i := range rooms {
		if _, ok := applied.Load(fmt.Sprint(i)); !ok {
			t.Fatalf("missing message %d", i)
		}
	}
}

func TestReadyWindowVisitsLaterWorkAndReturnsToRetries(t *testing.T) {
	j := openTestJournal(t, filepath.Join(t.TempDir(), "fairness.db"), func(ctx context.Context, _ Message) error {
		<-ctx.Done()
		return ctx.Err()
	}, 32)
	submit := func(i int) {
		t.Helper()
		if err := j.Submit(t.Context(), Message{Kind: "test.effect", Version: 1, Key: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i <= 24; i++ {
		submit(i)
	}
	// Model batches that failed slowly enough for every retry to be due.
	// Keep all records pending while another effect arrives mid-scan.
	var window scanWindow
	assertRange := func(first, last uint64) {
		t.Helper()
		group, _, err := j.ready(nil, &window)
		if err != nil || len(group) != int(last-first+1) {
			t.Fatalf("ready: %d messages, want %d..%d: %v", len(group), first, last, err)
		}
		for i, d := range group {
			if d.seq != first+uint64(i) {
				t.Fatalf("got sequence %d, want %d", d.seq, first+uint64(i))
			}
		}
	}
	assertRange(1, 16)
	submit(25)
	assertRange(17, 24)
	assertRange(1, 16)
	assertRange(17, 25)
}
