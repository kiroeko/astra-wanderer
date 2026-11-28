package backend

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPostgresMatchGateAcrossConnectionPools(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	peerStore, err := OpenPostgreSQL(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer peerStore.Close()
	first, peer := Matchmaker{store: store}, Matchmaker{store: peerStore}

	held, release := context.WithCancel(ctx)
	defer release()
	entered, finished := make(chan struct{}), make(chan error, 1)
	go func() {
		finished <- first.coordinate(held, 1, func() error {
			close(entered)
			<-held.Done()
			return held.Err()
		})
	}()
	select {
	case <-entered:
	case err := <-finished:
		t.Fatalf("first pool failed to acquire the gate: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	mustNotEnter := func() error {
		t.Error("independent pool entered an occupied matchmaking gate")
		return nil
	}
	if err := peer.coordinate(ctx, 0, mustNotEnter); err != nil {
		t.Fatalf("nonblocking tick should skip an occupied gate: %v", err)
	}
	if err := peer.coordinate(ctx, 1, mustNotEnter); !errors.Is(err, netcode.ErrRoomBusy) {
		t.Fatalf("waiting request did not time out as busy: %v", err)
	}
	release()
	if err := <-finished; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled holder did not release using a detached context: %v", err)
	}
	called := false
	if err := peer.coordinate(ctx, 1, func() error {
		called = true
		return nil
	}); err != nil || !called {
		t.Fatalf("independent pool could not acquire the released gate: %v", err)
	}
}
