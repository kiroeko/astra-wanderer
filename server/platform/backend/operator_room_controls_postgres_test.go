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
	if err != nil || local.Capacity != room.Capacity || local.Accepting != room.Accepting {
		t.Fatalf("failed audit changed the runtime policy: %+v, %v", local, err)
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
	record, err := api.beginRoomControl(ctx, operator.Identity, access, room.ID, "admission", key, digest, input)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := left.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - interval '1 second'
		WHERE id = $1`, host.node.ID); err != nil {
		t.Fatal(err)
	}
	_, err = api.beginRoomControl(ctx, operator.Identity, access, room.ID, "admission", key, digest, input)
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

func TestPostgresRoomControlRepairsUnacknowledgedPolicyCommit(t *testing.T) {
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

	capacity := 3
	input := roomControlInput{admission: &RoomAdmissionUpdate{Capacity: &capacity},
		listing: &roomdirectory.RoomListingUpdate{Labels: map[string]string{"phase": "committed"}}}
	digest, err := input.digest(room.ID, roomControlPolicy)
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
		record, err := api.beginRoomControl(ctx, operator.Identity, access, room.ID, roomControlPolicy, key, digest, input)
		if err != nil {
			t.Fatal(err)
		}
		// Commit in PostgreSQL and skip the in-memory completion, as when
		// the host loses the COMMIT acknowledgement.
		if _, err := api.commitRoomControl(ctx, operator.Identity, access, record, runtime, room, nil); err != nil {
			t.Fatal(err)
		}
	}()
	current, err := host.Get(room.ID)
	if err != nil || current.Labels["phase"] != "original" || current.Capacity != room.Capacity {
		t.Fatalf("fixture did not miss installing its committed listing: %+v, %v", current, err)
	}

	base := "/v1/admin/rooms/" + room.ID
	var receipt roomControlReceipt
	roomTestRequest(t, ctx, entry, "GET", base+"/control-operations/"+key, operator.AccessToken, "", 200, &receipt)
	if receipt.Status != roomControlApplied || receipt.Room == nil || receipt.Room.Labels["phase"] != "committed" || receipt.Room.Capacity != capacity {
		t.Fatalf("the other pool did not observe the committed listing: %+v", receipt)
	}
	var detail operatorRoomDetails
	roomTestRequest(t, ctx, entry, "GET", base, operator.AccessToken, "", 200, &detail)
	if detail.Labels["phase"] != "committed" || detail.Capacity != capacity {
		t.Fatalf("detail read did not repair the authoritative listing: %+v", detail)
	}
	roomTestRequest(t, ctx, worker, "PATCH", "/v1/rooms/"+room.ID+"/listing", owner.AccessToken, `{"labels":{"phase":"newest"}}`, 200, nil)
	var replay roomControlReceipt
	roomTestRequest(t, ctx, entry, "PATCH", base+"/policy", operator.AccessToken, `{"admission":{"capacity":3},"listing":{"labels":{"phase":"committed"}}}`, 200, &replay, key)
	roomTestRequest(t, ctx, entry, "GET", base, operator.AccessToken, "", 200, &detail)
	if !reflect.DeepEqual(receipt, replay) || detail.Labels["phase"] != "newest" {
		t.Fatalf("earlier approval replay rewrote the latest owner edit: receipt=%+v detail=%+v", replay, detail)
	}
}

func TestPostgresRoomControlResolvesAfterOriginalOperatorRevoked(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	_, host, entry, worker := roomTestHostsOnStores(t, ctx, left, right)
	owner := roomTestSession(t, ctx, left, Player, "game")
	resolver := roomTestSession(t, ctx, left, Admin, "operator")
	limited := roomTestSession(t, ctx, right, Operator, "operator")

	for _, action := range []string{"apply", "cancel"} {
		t.Run(action, func(t *testing.T) {
			original := roomTestSession(t, ctx, left, Operator, "operator")
			room, err := host.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Atomic policy " + action,
				Mode: "listing", Labels: map[string]string{"phase": "old"}}, "", false)
			if err != nil {
				t.Fatal(err)
			}
			base := "/v1/admin/rooms/" + room.ID
			topicRevision := func() uint64 {
				t.Helper()
				var revision uint64
				if err := right.db.QueryRowContext(ctx, `SELECT revision FROM live_topics WHERE topic = $1`, roomdirectory.Topic).Scan(&revision); err != nil {
					t.Fatal(err)
				}
				return revision
			}
			beforeRevision := topicRevision()
			body := `{"admission":{"capacity":3,"accepting":false,"reservation_seconds":34},"listing":{"labels":{"phase":"new"},"unlisted":true}}`
			item, err := host.controlledRoom(room.ID)
			if err != nil {
				t.Fatal(err)
			}
			runtime := item.room
			compare := func(view roomdirectory.RoomView, capacity int, accepting bool, ttl int, label string, unlisted bool) {
				t.Helper()
				if view.Capacity != capacity || view.Accepting != accepting || view.ReservationSeconds != ttl ||
					view.Labels["phase"] != label || view.Unlisted != unlisted {
					t.Fatalf("partial or incorrect room policy: %+v", view)
				}
			}
			readBoth := func(capacity int, accepting bool, ttl int, label string, unlisted bool) {
				t.Helper()
				view, err := roomdirectory.New(left.db).Get(ctx, room.ID)
				if err != nil {
					t.Fatal(err)
				}
				compare(view, capacity, accepting, ttl, label, unlisted)
				local, err := host.Get(room.ID)
				if err != nil {
					t.Fatal(err)
				}
				compare(local, capacity, accepting, ttl, label, unlisted)
				raw := runtime.Occupancy()
				if raw.Capacity != capacity || raw.Accepting != accepting || int(raw.ReservationTTL/time.Second) != ttl {
					t.Fatalf("raw room loop policy was partially modified: %+v", raw)
				}
			}

			roomTestRequest(t, ctx, entry, "PATCH", base+"/policy", original.AccessToken,
				`{"admission":{"capacity":3}}`, 400, nil, rand.Text())
			roomTestRequest(t, ctx, entry, "PATCH", base+"/policy", original.AccessToken,
				`{"admission":{"capacity":3},"listing":{"labels":{"bad":"invalid"}}}`, 400, nil, rand.Text())
			name := "room_policy_commit_" + strings.ToLower(rand.Text())
			query := fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN RAISE EXCEPTION 'deferred room control commit fault'; END $$;
				CREATE CONSTRAINT TRIGGER %s AFTER UPDATE ON room_control_operations
				DEFERRABLE INITIALLY DEFERRED FOR EACH ROW WHEN (NEW.room_id = '%s' AND NEW.applied_room IS NOT NULL)
				EXECUTE FUNCTION %s()`, name, name, room.ID, name)
			if _, err := left.db.ExecContext(ctx, query); err != nil {
				t.Fatal(err)
			}
			drop := fmt.Sprintf("DROP TRIGGER IF EXISTS %s ON room_control_operations; DROP FUNCTION IF EXISTS %s()", name, name)
			t.Cleanup(func() { _, _ = left.db.ExecContext(context.Background(), drop) })
			key := rand.Text()
			roomTestRequest(t, ctx, entry, "PATCH", base+"/policy", original.AccessToken, body, 500, nil, key)
			readBoth(room.Capacity, true, room.ReservationSeconds, "old", false)
			if _, err := right.db.ExecContext(ctx, drop); err != nil {
				t.Fatal(err)
			}

			roomTestRequest(t, ctx, entry, "DELETE", "/v1/admin/staff/"+original.ID, resolver.AccessToken, "", 204, nil)
			roomTestRequest(t, ctx, worker, "PATCH", base+"/policy", original.AccessToken, body, 401, nil, key)
			roomTestRequest(t, ctx, entry, "GET", base+"/pending-control", limited.AccessToken, "", 403, nil)
			var pending struct{ Operation *pendingRoomControl }
			roomTestRequest(t, ctx, entry, "GET", base+"/pending-control", resolver.AccessToken, "", 200, &pending)
			op := pending.Operation
			if op == nil || op.Status != roomControlPending || op.RequestedBy != original.ID || op.Revision != 1 || op.Key != key ||
				op.Previous.Capacity != room.Capacity || op.Previous.Labels["phase"] != "old" ||
				op.Update.Admission == nil || *op.Update.Admission.Capacity != 3 || op.Update.Listing.Labels["phase"] != "new" {
				t.Fatalf("pending intent was not discoverable after revocation: %+v", op)
			}
			path := base + "/control-operations/" + op.ID + "/resolution"
			resolution := fmt.Sprintf(`{"action":%q,"reason":"Verified the requested settings"}`, action)
			roomTestRequest(t, ctx, entry, "POST", path, limited.AccessToken, resolution, 403, nil)
			var receipt, replay roomControlReceipt
			roomTestRequest(t, ctx, entry, "POST", path, resolver.AccessToken, resolution, 200, &receipt)
			roomTestRequest(t, ctx, worker, "POST", path, resolver.AccessToken, resolution, 200, &replay)
			if receipt.ID != op.ID || receipt.Revision != op.Revision || !reflect.DeepEqual(receipt, replay) {
				t.Fatalf("resolution was not idempotent: receipt=%+v replay=%+v", receipt, replay)
			}
			opp := "apply"
			if action == "apply" {
				if topicRevision() != beforeRevision+1 {
					t.Fatal("one combined change must publish one room topic revision")
				}
				opp = "cancel"
				if receipt.Status != roomControlApplied || receipt.Room == nil {
					t.Fatalf("unexpected applied receipt: %+v", receipt)
				}
				readBoth(3, false, 34, "new", true)
			} else {
				if topicRevision() != beforeRevision {
					t.Fatal("cancellation or rollback unexpectedly published a room policy")
				}
				if receipt.Status != roomControlCanceled || receipt.Room != nil {
					t.Fatalf("unexpected cancellation receipt: %+v", receipt)
				}
				readBoth(room.Capacity, true, room.ReservationSeconds, "old", false)
			}
			roomTestRequest(t, ctx, worker, "POST", path, resolver.AccessToken,
				fmt.Sprintf(`{"action":%q,"reason":"conflicting retry"}`, opp), 409, nil)
			roomTestRequest(t, ctx, worker, "GET", base+"/pending-control", resolver.AccessToken, "", 200, &pending)
			if pending.Operation != nil {
				t.Fatalf("resolved operation is still pending: %+v", pending)
			}
			var auditCount int
			if err := right.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1
				AND actor_id = $2 AND details->>'operation_id' = $3 AND details->>'requested_by' = $4
				AND details->'resolution'->>'reason' = 'Verified the requested settings'`, room.ID, resolver.ID, op.ID,
				original.ID).Scan(&auditCount); err != nil || auditCount != 1 {
				t.Fatalf("resolution generated %d audit rows: %v", auditCount, err)
			}
		})
	}
}
