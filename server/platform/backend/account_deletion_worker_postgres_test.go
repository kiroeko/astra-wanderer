package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/kiroeko/astra-wanderer/server/platform/application/accountretirement"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresSelfDeletionCooldownAndCancellation(t *testing.T) {
	store, peerStore := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	left := guestTestHost(t, store, enableGuestFixture)
	right := guestTestHost(t, peerStore, enableGuestFixture)
	username, password := strings.ToLower(rand.Text()), rand.Text()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{
		Username: username, Password: password, DisplayName: "Restorable player",
	}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, "Saved character", "guest-fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	login := func(want int) Session {
		t.Helper()
		var session Session
		guestTestRequest(t, ctx, right, http.MethodPost, "/v1/sessions", "", map[string]string{
			"username": username, "password": password,
		}, want, &session)
		return session
	}
	submit := func(session Session) string {
		t.Helper()
		key := guestTestKey()
		var status AccountDeletionStatus
		guestTestRequest(t, ctx, left, http.MethodDelete, "/v1/accounts/me", session.AccessToken, map[string]string{
			"confirm_account_id": account.ID, "password": password, "deletion_key": key,
		}, http.StatusAccepted, &status)
		if status.State != "cooldown" || status.PurgeAfter.Sub(status.RequestedAt) != 30*24*time.Hour {
			t.Fatalf("request does not have a full 30 day cooling period: %+v", status)
		}
		return key
	}

	old := login(http.StatusCreated)
	key := submit(old)
	worker := right.Config.Handler.(*API).deletions
	if err := worker.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	var retainedUsername, retainedName string
	if err := store.db.QueryRowContext(ctx, `SELECT a.username, c.name FROM accounts a JOIN characters c ON c.account_id=a.id
		WHERE c.id=$1`, character.ID).Scan(&retainedUsername, &retainedName); err != nil ||
		retainedUsername != username || retainedName != "Saved character" {
		t.Fatalf("cooldown changed the credentials or save: %q %q %v", retainedUsername, retainedName, err)
	}
	guestTestRequest(t, ctx, right, http.MethodGet, "/v1/accounts/me", old.AccessToken, nil, http.StatusUnauthorized, nil)
	login(http.StatusUnauthorized)

	const receiptPath = "/v1/account-deletions/current"
	const cancelPath = receiptPath + "/cancel"
	guestTestRequest(t, ctx, right, http.MethodPost, cancelPath, guestTestKey(), map[string]string{"password": password}, http.StatusNotFound, nil)
	guestTestRequest(t, ctx, left, http.MethodPost, cancelPath, key, map[string]string{"password": "wrong-password"}, http.StatusForbidden, nil)
	for _, host := range []*httptest.Server{left, right} {
		var cancelled AccountDeletionStatus
		guestTestRequest(t, ctx, host, http.MethodPost, cancelPath, key, map[string]string{"password": password}, http.StatusOK, &cancelled)
		if cancelled.State != "cancelled" || cancelled.CancelledAt == nil {
			t.Fatalf("lost the cancellation receipt: %+v", cancelled)
		}
	}
	guestTestRequest(t, ctx, right, http.MethodGet, "/v1/accounts/me", old.AccessToken, nil, http.StatusUnauthorized, nil)
	fresh := login(http.StatusCreated)
	key = submit(fresh)
	expireSelfDeletion(t, store, account.ID)
	guestTestRequest(t, ctx, left, http.MethodPost, cancelPath, key, map[string]string{"password": password}, http.StatusConflict, nil)
	if err := worker.ProcessNext(ctx); err != nil {
		t.Fatal(err)
	}
	var completed AccountDeletionStatus
	guestTestRequest(t, ctx, left, http.MethodGet, receiptPath, key, nil, http.StatusOK, &completed)
	if completed.State != "complete" || completed.CompletedAt == nil {
		t.Fatalf("expired account did not finish purging: %+v", completed)
	}
}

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

	expireSelfDeletion(t, first, session.ID)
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
	digest, _ := credentials.TokenHash(deletionKey)
	if _, err := second.DB().ExecContext(ctx, `UPDATE account_deletions SET completed_at =
		statement_timestamp() - INTERVAL '30 days 1 second' WHERE request_hash = $1`, digest[:]); err != nil {
		t.Fatal(err)
	}
	guestTestRequest(t, ctx, left, http.MethodGet, receipt, deletionKey, nil, http.StatusNotFound, nil)
	if err := worker.deletions.PruneReceipts(ctx); err != nil {
		t.Fatal(err)
	}
	if err := second.DB().QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM account_deletions WHERE request_hash = $1)", digest[:]).
		Scan(&exists); err != nil || exists {
		t.Fatalf("expired deletion receipt still present: %t (%v)", exists, err)
	}
}

func expireSelfDeletion(t *testing.T, store *Store, account string) {
	t.Helper()
	execAccountPurgeFixture(t, store, `UPDATE account_deletions SET purge_after = statement_timestamp(),
		cancel_until = statement_timestamp() WHERE account_id = $1`, account)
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
