package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresRoomAdmissionUpdateAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, host, entry := roomTestHosts(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	other := roomTestSession(t, ctx, store, Player, "game")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Admission fixture", Mode: "listing"}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	roomPath := "/v1/rooms/" + room.ID
	adminPath := "/v1/admin/rooms/" + room.ID + "/admission"
	edit := func(path string, player Session, payload string, status int) {
		t.Helper()
		if path == adminPath {
			roomTestRequest(t, ctx, entry, http.MethodPatch, path, player.AccessToken, payload, status, nil, rand.Text())
			return
		}
		roomTestRequest(t, ctx, entry, http.MethodPatch, path, player.AccessToken, payload, status, nil)
	}
	listed := func() bool {
		var results []roomdirectory.RoomView
		roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/rooms?mode=listing&min_seats=1",
			other.AccessToken, "", http.StatusOK, &results)
		return slices.ContainsFunc(results, func(view roomdirectory.RoomView) bool { return view.ID == room.ID })
	}
	view := func() roomdirectory.RoomView {
		var result roomdirectory.RoomView
		roomTestRequest(t, ctx, entry, http.MethodGet, roomPath, owner.AccessToken, "", http.StatusOK, &result)
		return result
	}
	newCharacter := func(owner Session, name string) Character {
		t.Helper()
		character, err := store.CreateCharacter(ctx, owner.ID, name, "fixture", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	reserve := func(owner Session, character Character, status int) admission.Grant {
		t.Helper()
		var grant admission.Grant
		var output any
		if status == http.StatusCreated {
			output = &grant
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, roomPath+"/reservations", owner.AccessToken,
			`{"character_id":"`+character.ID+`"}`, status, output)
		return grant
	}

	first := newCharacter(owner, "First")
	second := newCharacter(other, "Second")
	third := newCharacter(other, "Third")
	grant := reserve(owner, first, http.StatusCreated)
	reserve(other, second, http.StatusCreated)
	edit(roomPath+"/admission", other, `{"capacity":1}`, http.StatusForbidden)
	edit(roomPath+"/admission", owner, `{"capacity":100}`, http.StatusBadRequest)
	edit(roomPath+"/admission", owner, `{"reservation_seconds":0}`, http.StatusBadRequest)
	edit(roomPath+"/admission", owner, `{"capacity":1,"reservation_seconds":73}`, http.StatusNoContent)
	changed := view()
	if changed.Capacity != 1 || changed.ReservationSeconds != 73 || changed.Reserved != 2 || !changed.Accepting || listed() {
		t.Fatalf("cross-host shrink did not preserve tickets and hide the full room from open-seat search: %+v", changed)
	}
	retry := reserve(owner, first, http.StatusCreated)
	if grant.Ticket != retry.Ticket || !grant.ExpiresAt.Equal(retry.ExpiresAt) {
		t.Fatalf("old grant changed after editing admission: %v vs %v", grant.ExpiresAt, retry.ExpiresAt)
	}
	reserve(other, third, http.StatusConflict)

	edit(adminPath, operator, `{"accepting":false}`, http.StatusOK)
	edit(roomPath+"/admission", owner, `{"capacity":5}`, http.StatusNoContent)
	if actual := view(); actual.Capacity != 5 || actual.Accepting || listed() {
		t.Fatalf("growing the room reopened a manually locked room: %+v", actual)
	}
	reserve(other, third, http.StatusConflict)
	edit(adminPath, operator, `{"accepting":true}`, http.StatusOK)
	if !listed() {
		t.Fatal("remote open-seat query did not observe manual unlock")
	}
	start := time.Now()
	newGrant := reserve(other, third, http.StatusCreated)
	if ttl := newGrant.ExpiresAt.Sub(start); ttl < 73*time.Second || ttl > 74*time.Second {
		t.Fatalf("new cross-host reservation used the wrong TTL: %v", ttl)
	}
	// Hold the live topic so maintenance has sampled the old occupancy and
	// holds the changed row while the new policy waits on the affected room.
	if _, err := store.db.ExecContext(ctx, `UPDATE hosted_rooms SET snapshot = snapshot || '{"capacity":0}'::jsonb WHERE id = $1`, room.ID); err != nil {
		t.Fatal(err)
	}
	blocker, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var blockerPID int
	if err := blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM live_topics WHERE topic = $1 FOR UPDATE`, roomdirectory.ModeTopic(room.Mode)).Scan(&blockerPID); err != nil {
		t.Fatal(err)
	}
	refreshDone, updateDone := make(chan error, 1), make(chan error, 1)
	go func() { refreshDone <- host.refreshOccupancy(ctx) }()
	for {
		select {
		case err := <-refreshDone:
			t.Fatalf("maintenance completed before reaching the topic lock: %v", err)
		default:
		}
		var pending bool
		if err := store.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)))`, blockerPID).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending {
			break
		}
		time.Sleep(time.Millisecond)
	}
	newCapacity := 4
	go func() {
		_, err := host.UpdateAdmission(ctx, room.ID, owner.ID, false, RoomAdmissionUpdate{Capacity: &newCapacity})
		updateDone <- err
	}()
	select {
	case err := <-updateDone:
		t.Fatalf("policy mutation completed before the room's previous snapshot published: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	for _, done := range []chan error{refreshDone, updateDone} {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if current := view(); current.Capacity != newCapacity || current.Reserved != 3 {
		t.Fatalf("concurrent directory publication lost newest occupancy: %+v", current)
	}
}
