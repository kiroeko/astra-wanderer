package backend

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPostgresOperatorSaveSlots(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	reader := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	owner := roomTestSession(t, ctx, store, Player, "game")
	other := roomTestSession(t, ctx, store, Player, "game")
	collection := operatorStorageFixtureCollection()
	first := operatorStorageWriteTestHost(t, store, collection)
	second := operatorStorageWriteTestHost(t, peer, collection)
	base := "/v1/admin/accounts/" + owner.ID + "/save-slots"
	slot := base + "/63"
	send := func(host *API, session Session, method, path, key, body string) *httptest.ResponseRecorder {
		return operatorStorageWriteTestRequest(ctx, host, session.AccessToken, method, path, key, body)
	}
	readMetadata := func(response *httptest.ResponseRecorder) SaveSlotMetadata {
		t.Helper()
		operatorStorageStatus(t, response, http.StatusOK)
		var meta SaveSlotMetadata
		if err := json.Unmarshal(response.Body.Bytes(), &meta); err != nil || meta.Slot != 63 ||
			!validObjectRevision(meta.Revision) || meta.UpdatedAt.IsZero() || strings.Contains(response.Body.String(), `"value"`) {
			t.Fatalf("invalid or sensitive save-slot receipt: %s (%v)", response.Body, err)
		}
		return meta
	}

	const create = `{"revision":"","reason":"recover slot","value":[18446744073709551615,"private-payload"]}`
	operatorStorageStatus(t, send(first, Session{}, "GET", base, "", ""), 401)
	operatorStorageStatus(t, send(first, owner, "GET", base, "", ""), 403)
	operatorStorageStatus(t, send(first, moderator, "GET", base, "", ""), 403)
	operatorStorageStatus(t, send(first, reader, "PUT", slot, "create", create), 403)
	operatorStorageStatus(t, send(first, admin, "PUT", slot, "", create), 400)
	operatorStorageStatus(t, send(first, admin, "PUT", slot, "create", `{"reason":"nothing","value":null}`), 400)
	empty := send(first, reader, "GET", base, "", "")
	operatorStorageStatus(t, empty, 200)
	if strings.TrimSpace(empty.Body.String()) != `{"slots":[]}` {
		t.Fatalf("incorrect empty directory: %s", empty.Body)
	}

	created := readMetadata(send(first, admin, "PUT", slot, "create", create))
	replay := readMetadata(send(second, admin, "PUT", slot, "create",
		strings.Replace(create, `[18446744073709551615,"private-payload"]`, `[ 18446744073709551615 , "private-payload" ]`, 1)))
	if replay != created {
		t.Fatalf("cross-host replay changed its receipt: %+v / %+v", created, replay)
	}
	operatorStorageStatus(t, send(second, admin, "PUT", slot, "create",
		strings.Replace(create, "private-payload", "different", 1)), 409)

	list := send(second, reader, "GET", base, "", "")
	operatorStorageStatus(t, list, 200)
	if !strings.Contains(list.Body.String(), created.Revision) || strings.Contains(list.Body.String(), "value") {
		t.Fatalf("directory leaked the slot content or omitted its metadata: %s", list.Body)
	}
	detail := send(second, reader, "GET", slot, "", "")
	operatorStorageStatus(t, detail, 200)
	var record struct {
		SaveSlot
		ValueJSON string `json:"value_json"`
	}
	if err := json.Unmarshal(detail.Body.Bytes(), &record); err != nil || record.SaveSlotMetadata != created ||
		record.ValueJSON != `[18446744073709551615,"private-payload"]` || string(record.Value) != record.ValueJSON {
		t.Fatalf("operator detail did not preserve the value: %s (%v)", detail.Body, err)
	}
	operatorStorageStatus(t, send(second, other, "GET", "/v1/save-slots/63", "", ""), 404)
	operatorStorageStatus(t, send(second, owner, "GET", "/v1/save-slots/63", "", ""), 200)

	update := fmt.Sprintf(`{"revision":%q,"reason":"save explicit null","value":null}`, created.Revision)
	updated := readMetadata(send(second, admin, "PUT", slot, "update", update))
	if updated.Revision == created.Revision {
		t.Fatal("successful edit did not change the revision")
	}
	operatorStorageStatus(t, send(first, admin, "PUT", slot, "stale", update), 409)
	operatorStorageStatus(t, send(first, admin, "DELETE", slot, "stale-delete",
		fmt.Sprintf(`{"revision":%q,"reason":"stale"}`, created.Revision)), 409)
	remove := fmt.Sprintf(`{"revision":%q,"reason":"remove slot"}`, updated.Revision)
	operatorStorageStatus(t, send(first, reader, "DELETE", slot, "remove", remove), 403)
	operatorStorageStatus(t, send(first, admin, "DELETE", slot, "remove", remove), 204)
	operatorStorageStatus(t, send(second, admin, "DELETE", slot, "remove", remove), 204)
	operatorStorageStatus(t, send(second, reader, "GET", slot, "", ""), 404)

	var audits, leaked int
	if err := peer.db.QueryRowContext(ctx, `SELECT COUNT(*), COUNT(*) FILTER (WHERE details::text LIKE '%private-payload%')
		FROM audit_log WHERE actor_id = $1 AND target = $2 AND action IN ($3, $4) AND outcome = 'success'`,
		admin.ID, owner.ID, operatorSaveSlotWrite, operatorSaveSlotDelete).Scan(&audits, &leaked); err != nil || audits != 3 || leaked != 0 {
		t.Fatalf("incorrect audit trail: %d events, %d with private data (%v)", audits, leaked, err)
	}
	var containsPrivate bool
	if err := peer.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM operator_mutation_receipts WHERE actor_id = $1
		AND (response_data::text LIKE '%private-payload%' OR response_data->>'account_id' IS NOT NULL))`, admin.ID).
		Scan(&containsPrivate); err != nil || containsPrivate {
		t.Fatalf("operator receipt retained the target's save data: %v (%v)", containsPrivate, err)
	}
}
