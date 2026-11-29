package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresRoomReconnectLocatorFollowsSeatAuthority(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	f := prepareRecoveryDirectory(t, ctx, nil)
	api, err := NewAPI(f.store, f.right, APIOptions{Templates: []CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	entry := httptest.NewServer(api)
	defer entry.Close()
	path := "/v1/rooms/" + f.room.ID + "/members/" + f.characters[0].ID + "/reconnect"
	read := func(token string, want int) admission.SeatLocation {
		t.Helper()
		var result admission.SeatLocation
		var output any
		if want == http.StatusOK {
			output = &result
		}
		roomTestRequest(t, ctx, entry, http.MethodGet, path, token, "", want, output)
		return result
	}
	bound := f.players[0]
	initial := read(bound.AccessToken, http.StatusOK)
	if initial.Node == nil || initial.Node.ID != f.old.node.ID || initial.Generation != f.old.directory.incarnation || initial.State != "ready" {
		t.Fatalf("incorrect initial host: %+v", initial)
	}
	read(f.players[1].AccessToken, http.StatusNotFound)
	sibling, err := InTx(ctx, f.store, func(tx *sql.Tx) (Session, error) {
		return issueSession(ctx, tx, Identity{Account: bound.Account, SessionID: rand.Text(), Scope: "game"}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	read(sibling.AccessToken, http.StatusNotFound)
	expireRecoveryHost(t, ctx, f, f.old)
	var recoverUntil time.Time
	if err := f.store.db.QueryRowContext(ctx, `SELECT recover_until FROM hosted_room_checkpoints WHERE room_id = $1`, f.room.ID).Scan(&recoverUntil); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE hosted_room_checkpoints SET recover_until = h.lease_until + INTERVAL '27 seconds'
		FROM room_hosts h WHERE room_id = $1 AND h.id = $2`, f.room.ID, f.old.node.ID); err != nil {
		t.Fatal(err)
	}
	read(bound.AccessToken, http.StatusNotFound)
	if _, err := f.store.db.ExecContext(ctx, `UPDATE hosted_room_checkpoints SET recover_until = $2 WHERE room_id = $1`, f.room.ID, recoverUntil); err != nil {
		t.Fatal(err)
	}
	assertHidden := func() {
		t.Helper()
		location := read(bound.AccessToken, http.StatusOK)
		if location.State != "recovering" || location.Node != nil || location.Generation != "" {
			t.Fatalf("locator exposed an unavailable endpoint: %+v", location)
		}
	}
	assertHidden()
	candidate, err := f.left.directory.loadRecoveryCandidate(ctx, f.room.ID)
	if err != nil {
		t.Fatal(err)
	}
	claim, err := f.left.directory.claimRecovery(ctx, candidate, rand.Text())
	if err != nil {
		t.Fatal(err)
	}
	assertHidden()
	if _, err := f.reconstruct(f.left, func(room *netcode.Room) error {
		return f.left.directory.completeRecovery(ctx, claim, room)
	}); err != nil {
		t.Fatal(err)
	}
	ready := read(bound.AccessToken, http.StatusOK)
	if ready.State != "ready" || ready.Node == nil || *ready.Node != f.left.node || ready.Generation != f.left.directory.incarnation ||
		ready.Generation == initial.Generation {
		t.Fatalf("locator did not switch to the new authority: %+v", ready)
	}
	if _, err := f.store.db.ExecContext(ctx, `UPDATE accounts SET room_access_generation = room_access_generation + 1 WHERE id = $1`, bound.ID); err != nil {
		t.Fatal(err)
	}
	read(bound.AccessToken, http.StatusNotFound)
}
