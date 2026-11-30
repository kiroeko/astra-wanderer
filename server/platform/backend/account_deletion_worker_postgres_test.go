package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountretirement"
	"net/http"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresAccountDeletionRecoversOnAnotherHost(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	interrupted := errors.New("host interrupted during game cleanup")
	neighbor := roomTestSession(t, ctx, first, Player, "game")
	world, err := first.openWorld(ctx, neighbor.ID, "purge-fixture", json.RawMessage(`{"visited":true}`))
	if err != nil {
		t.Fatal(err)
	}
	clearVisit := func(ctx context.Context, tx *sql.Tx, _ string) error {
		saved, err := worlds.LockTx(ctx, tx, world.ID)
		if err != nil {
			return err
		}
		_, err = worlds.SaveTx(ctx, tx, saved, json.RawMessage(`{}`))
		return err
	}
	checkWorld := func(revision uint64, visited bool) {
		t.Helper()
		saved, err := second.world(ctx, world.ID)
		if err != nil {
			t.Fatal(err)
		}
		var state struct{ Visited bool }
		if err := json.Unmarshal(saved.Data, &state); err != nil || saved.Revision != revision || state.Visited != visited {
			t.Fatalf("unexpected neighbor's world after cleanup: %+v (%v)", saved, err)
		}
	}
	left := guestTestHost(t, first, func(options *APIOptions) {
		enableGuestFixture(options)
		options.PurgeGameData = func(ctx context.Context, tx *sql.Tx, account string) error {
			if err := clearVisit(ctx, tx, account); err != nil {
				return err
			}
			return interrupted
		}
	})
	right := guestTestHost(t, second, func(options *APIOptions) {
		enableGuestFixture(options)
		options.PurgeGameData = clearVisit
	})
	sessionKey, deletionKey := guestTestKey(), guestTestKey()
	session := startGuestFixture(t, ctx, left, sessionKey, "Departing player")
	guestTestRequest(t, ctx, left, http.MethodDelete, "/v1/accounts/me", session.AccessToken, map[string]string{
		"confirm_account_id": session.ID, "guest_key": sessionKey, "deletion_key": deletionKey,
	}, http.StatusAccepted, nil)

	if err := left.Config.Handler.(*API).deletions.ProcessNext(ctx); !errors.Is(err, interrupted) {
		t.Fatalf("first worker did not fail during cleanup: %v", err)
	}
	checkWorld(1, true)
	worker := right.Config.Handler.(*API)
	if err := worker.deletions.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	const receipt = "/v1/account-deletions/current"
	var status AccountDeletionStatus
	guestTestRequest(t, ctx, right, http.MethodGet, receipt, deletionKey, nil, http.StatusOK, &status)
	if status.State != "pending" || status.CompletedAt != nil {
		t.Fatalf("receipt before retry: %+v", status)
	}
	guestTestRequest(t, ctx, right, http.MethodGet, "/v1/accounts/me", session.AccessToken, nil, http.StatusUnauthorized, nil)

	// Advance the claim deadline without a wall-clock wait.
	if _, err := second.DB().ExecContext(ctx, "UPDATE account_deletions SET retry_at = statement_timestamp() WHERE account_id = $1", session.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.deletions.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	guestTestRequest(t, ctx, right, http.MethodGet, receipt, deletionKey, nil, http.StatusOK, &status)
	if status.State != "complete" || status.CompletedAt == nil || status.CompletedAt.Before(status.RequestedAt) {
		t.Fatalf("receipt after retry: %+v", status)
	}
	checkWorld(2, false)
	var exists bool
	if err := second.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM accounts WHERE id = $1)", session.ID).
		Scan(&exists); err != nil || exists {
		t.Fatalf("deleted account still present: %t (%v)", exists, err)
	}
	if _, err := second.DB().ExecContext(ctx, `UPDATE account_deletions SET completed_at =
		statement_timestamp() - INTERVAL '30 days 1 second' WHERE account_id = $1`, session.ID); err != nil {
		t.Fatal(err)
	}
	guestTestRequest(t, ctx, left, http.MethodGet, receipt, deletionKey, nil, http.StatusNotFound, nil)
	if err := worker.deletions.PruneReceipts(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM account_deletions WHERE account_id = $1)", session.ID).
		Scan(&exists); err != nil || exists {
		t.Fatalf("expired deletion receipt still present: %t (%v)", exists, err)
	}
}

func TestPostgresAccountDeletionWaitsForLeasedRoom(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host := newDirectoryTestHost(t, rand.Text())
	if err := publishTestCluster(ctx, host, store, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = host.ReleaseHost(context.Background()) })
	owner := accountPurgeTestCharacter(t, store, "Departing room owner")
	room := roomdirectory.RoomView{ID: rand.Text(), Owner: owner.AccountID, Node: host.node, Capacity: 4, Accepting: true,
		CreateRoom: roomdirectory.CreateRoom{Name: "Leased room", Mode: "arena"}}
	if err := host.directory.publish(ctx, room, "", "", false); err != nil {
		t.Fatal(err)
	}
	expire := `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second' WHERE id = $1`
	execAccountPurgeFixture(t, store, expire, host.node.ID)
	execAccountPurgeFixture(t, store, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, owner.AccountID)

	// Reproduce the database visibility window while a timely renewal locks
	// the row but the worker can still see the prior, expired lease value.
	renewal, err := store.DB().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer renewal.Rollback()
	if _, err := renewal.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() + INTERVAL '10 seconds' WHERE id = $1`, host.node.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.deleteExpiredAccountPlacements(ctx, owner.AccountID); err != nil {
		t.Fatal(err)
	}
	checkRooms := func() error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, accountretirement.RequireReleasedRoomsTx(ctx, tx, owner.AccountID)
		})
		return err
	}
	if err := checkRooms(); !errors.Is(err, ErrAccountDeletionPending) {
		t.Fatalf("purge proceeded with a locked host lease: %v", err)
	}
	if err := renewal.Commit(); err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, expire, host.node.ID)
	if err := store.deleteExpiredAccountPlacements(ctx, owner.AccountID); err != nil {
		t.Fatal(err)
	}
	if err := checkRooms(); err != nil {
		t.Fatalf("purge still blocked after an expired host was removed: %v", err)
	}
}
