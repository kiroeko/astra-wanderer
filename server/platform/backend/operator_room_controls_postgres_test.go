package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresOperatorRoomControlReceiptsAndRollback(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, host, entry, worker := roomTestHostsOnStores(t, ctx, left, right)
	owner := roomTestSession(t, ctx, left, Player, "game")
	operator := roomTestSession(t, ctx, left, Operator, "operator")
	another := roomTestSession(t, ctx, right, Operator, "operator")
	room, err := host.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Control receipts", Mode: "listing"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := host.refreshOccupancy(ctx); err != nil {
		t.Fatal(err)
	}
	base := "/v1/admin/rooms/" + room.ID
	key := rand.Text()
	body := `{"capacity":3,"accepting":false}`
	status := base + "/control-operations/" + key

	roomTestRequest(t, ctx, entry, "PATCH", base+"/admission", operator.AccessToken, body, 400, nil)
	exec := func(query string) {
		t.Helper()
		if _, err := left.db.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	constraint := "room_control_audit_" + strings.ToLower(rand.Text())
	exec(fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s CHECK
		(action <> 'room_admission' OR target <> '%s') NOT VALID`, constraint, room.ID))
	t.Cleanup(func() {
		_, _ = left.db.ExecContext(context.Background(), "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint)
	})
	roomTestRequest(t, ctx, entry, "PATCH", base+"/admission", operator.AccessToken, body, 500, nil, key)

	var pending roomControlReceipt
	roomTestRequest(t, ctx, worker, "GET", status, operator.AccessToken, "", 200, &pending)
	roomTestRequest(t, ctx, entry, "GET", status, another.AccessToken, "", 404, nil)
	if pending.ID == "" || pending.Key != key || pending.Status != roomControlPending || pending.Room != nil || pending.Revision != 1 {
		t.Fatalf("unexpected pending receipt: %+v", pending)
	}
	local, err := host.Get(room.ID)
	if err != nil || local.Capacity != 3 || local.Accepting {
		t.Fatalf("the failure did not occur after applying the room policy: %+v, %v", local, err)
	}
	// A sweep may run before the operator's retry. It must preserve the last
	// completed admission projection while the runtime policy is in effect.
	if err := host.refreshOccupancy(ctx); err != nil {
		t.Fatal(err)
	}
	published, err := roomdirectory.New(left.db).Get(ctx, room.ID)
	if err != nil || published.Capacity != room.Capacity || published.Accepting != room.Accepting {
		t.Fatalf("failed audit leaked an occupancy publication: %+v, %v", published, err)
	}
	roomTestRequest(t, ctx, entry, "PATCH", base+"/listing", operator.AccessToken, `{"unlisted":true}`, 409, nil, rand.Text())
	roomTestRequest(t, ctx, entry, "PATCH", "/v1/rooms/"+room.ID+"/admission", owner.AccessToken, `{"capacity":4}`, 409, nil)

	exec("ALTER TABLE audit_log DROP CONSTRAINT " + constraint)
	var applied, replay, queried roomControlReceipt
	roomTestRequest(t, ctx, worker, "PATCH", base+"/admission", operator.AccessToken, body, 200, &applied, key)
	roomTestRequest(t, ctx, entry, "PATCH", base+"/admission", operator.AccessToken, body, 200, &replay, key)
	roomTestRequest(t, ctx, entry, "GET", status, operator.AccessToken, "", 200, &queried)
	if applied.ID != pending.ID || applied.Status != roomControlApplied || applied.Room == nil ||
		applied.Room.Capacity != 3 || applied.Room.Accepting || !reflect.DeepEqual(applied, replay) || !reflect.DeepEqual(applied, queried) {
		t.Fatalf("unstable receipt: applied=%+v replay=%+v query=%+v", applied, replay, queried)
	}
	roomTestRequest(t, ctx, worker, "PATCH", base+"/admission", operator.AccessToken, `{"capacity":4}`, 409, nil, key)

	var newest roomControlReceipt
	roomTestRequest(t, ctx, entry, "PATCH", base+"/admission", operator.AccessToken, `{"capacity":4}`, 200, &newest, rand.Text())
	roomTestRequest(t, ctx, entry, "PATCH", base+"/admission", operator.AccessToken, body, 200, &replay, key)
	local, err = host.Get(room.ID)
	if err != nil || newest.Revision != 2 || local.Capacity != 4 || !reflect.DeepEqual(applied, replay) {
		t.Fatalf("earlier request replay overwrote current controls: current=%+v, %v", local, err)
	}
	var auditCount int
	if err := right.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log
		WHERE action = 'room_admission' AND target = $1 AND details->>'request_key' = $2`, room.ID, key).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("the operation was audited %d times: %v", auditCount, err)
	}
}

func TestPostgresBlockedRoomControlDoesNotHoldAnotherRoom(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, host, entry, _ := roomTestHostsOnStores(t, ctx, left, right)
	owner := roomTestSession(t, ctx, left, Player, "game")
	operator := roomTestSession(t, ctx, left, Operator, "operator")
	create := func(name string) roomdirectory.RoomView {
		room, err := host.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: name, Mode: "listing"}, "")
		if err != nil {
			t.Fatal(err)
		}
		return room
	}
	a, b := create("Blocked room"), create("Independent room")
	blocker, err := left.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Rollback()
	var pid int
	if err := blocker.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM hosted_rooms WHERE id = $1 FOR UPDATE`, a.ID).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := host.UpdateListing(ctx, a.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Labels: map[string]string{"phase": "blocked"}})
		done <- err
	}()
	for {
		var waiting bool
		if err := left.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE $1 = ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("listing did not wait on its database row: %v", err)
		case <-ctx.Done():
			t.Fatal("listing did not reach the row lock")
		case <-time.After(5 * time.Millisecond):
		}
	}
	renewCtx, stopRenew := context.WithTimeout(ctx, time.Second)
	defer stopRenew()
	if err := host.directory.renew(renewCtx); err != nil {
		t.Fatalf("the blocked edit held the lease row: %v", err)
	}
	var changed roomControlReceipt
	roomTestRequest(t, ctx, entry, "PATCH", "/v1/admin/rooms/"+b.ID+"/listing", operator.AccessToken,
		`{"labels":{"phase":"live"}}`, 200, &changed, rand.Text())
	if changed.Room == nil || changed.Room.Labels["phase"] != "live" {
		t.Fatalf("independent room did not update: %+v", changed)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPostgresRoomControlRejectsExpiredAuthority(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, host, entry, worker := roomTestHostsOnStores(t, ctx, left, right)
	owner := roomTestSession(t, ctx, left, Player, "game")
	operator := roomTestSession(t, ctx, left, Operator, "operator")
	room, err := host.Create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Control authority", Mode: "listing"}, "")
	if err != nil {
		t.Fatal(err)
	}

	api := worker.Config.Handler.(*API)
	access, _ := tokenHash(operator.AccessToken)
	key, capacity := rand.Text(), 3
	input := roomControlInput{admission: &RoomAdmissionUpdate{Capacity: &capacity}}
	digest, err := input.digest(room.ID, "admission")
	if err != nil {
		t.Fatal(err)
	}
	record, err := api.beginRoomControl(ctx, operator.Identity, access, room.ID, "admission", key, digest)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := left.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - interval '1 second'
		WHERE id = $1`, host.node.ID); err != nil {
		t.Fatal(err)
	}
	_, err = api.beginRoomControl(ctx, operator.Identity, access, room.ID, "admission", key, digest)
	if !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("retry got through an expired database lease: %v", err)
	}
	_, err = InTx(ctx, right, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, host.directory.lockControlledRoom(ctx, tx, room.ID)
	})
	if !errors.Is(err, roomdirectory.ErrUnavailable) {
		t.Fatalf("room projection was not fenced: %v", err)
	}
	var stale roomControlReceipt
	roomTestRequest(t, ctx, entry, "GET", "/v1/admin/rooms/"+room.ID+"/control-operations/"+key, operator.AccessToken, "", 200, &stale)
	if stale.ID != record.ID || stale.Status != roomControlStale || stale.Room != nil {
		t.Fatalf("unexpected stale receipt: %+v", stale)
	}
	current, err := host.Get(room.ID)
	if err != nil || current.Capacity != room.Capacity {
		t.Fatalf("the expired operation changed its old runtime: %+v, %v", current, err)
	}
}

func TestPostgresRoomControlRepairsUnacknowledgedListingCommit(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, host, entry, worker := roomTestHostsOnStores(t, ctx, left, right)
	owner := roomTestSession(t, ctx, left, Player, "game")
	operator := roomTestSession(t, ctx, left, Operator, "operator")
	room, err := host.Create(ctx, owner.ID,
		roomdirectory.CreateRoom{Name: "Listing acknowledgement", Mode: "listing", Labels: map[string]string{"phase": "original"}}, "")
	if err != nil {
		t.Fatal(err)
	}

	api := worker.Config.Handler.(*API)
	access, _ := tokenHash(operator.AccessToken)
	key := rand.Text()
	input := roomControlInput{listing: &roomdirectory.RoomListingUpdate{Labels: map[string]string{"phase": "committed"}}}
	digest, err := input.digest(room.ID, "listing")
	if err != nil {
		t.Fatal(err)
	}
	release, err := host.lockRoomControl(ctx, room.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer release()
		runtime, err := host.prepareRoomControl(room.ID, operator.ID, true, input)
		if err != nil {
			t.Fatal(err)
		}
		record, err := api.beginRoomControl(ctx, operator.Identity, access, room.ID, "listing", key, digest)
		if err != nil {
			t.Fatal(err)
		}
		// Commit in PostgreSQL and skip the in-memory completion, as when
		// the host loses the COMMIT acknowledgement.
		if _, err := api.commitRoomControl(ctx, operator.Identity, access, record, runtime, room, input); err != nil {
			t.Fatal(err)
		}
	}()
	current, err := host.Get(room.ID)
	if err != nil || current.Labels["phase"] != "original" {
		t.Fatalf("fixture did not miss installing its committed listing: %+v, %v", current, err)
	}

	base := "/v1/admin/rooms/" + room.ID
	var receipt roomControlReceipt
	roomTestRequest(t, ctx, entry, "GET", base+"/control-operations/"+key, operator.AccessToken, "", 200, &receipt)
	if receipt.Status != roomControlApplied || receipt.Room == nil || receipt.Room.Labels["phase"] != "committed" {
		t.Fatalf("the other pool did not observe the committed listing: %+v", receipt)
	}
	var detail operatorRoomDetails
	roomTestRequest(t, ctx, entry, "GET", base, operator.AccessToken, "", 200, &detail)
	if detail.Labels["phase"] != "committed" {
		t.Fatalf("detail read did not repair the authoritative listing: %+v", detail)
	}
	roomTestRequest(t, ctx, worker, "PATCH", "/v1/rooms/"+room.ID+"/listing", owner.AccessToken, `{"labels":{"phase":"newest"}}`, 200, nil)
	var replay roomControlReceipt
	roomTestRequest(t, ctx, entry, "PATCH", base+"/listing", operator.AccessToken, `{"labels":{"phase":"committed"}}`, 200, &replay, key)
	roomTestRequest(t, ctx, entry, "GET", base, operator.AccessToken, "", 200, &detail)
	if !reflect.DeepEqual(receipt, replay) || detail.Labels["phase"] != "newest" {
		t.Fatalf("earlier approval replay rewrote the latest owner edit: receipt=%+v detail=%+v", replay, detail)
	}
}
