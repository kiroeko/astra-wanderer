package backend

import (
	"crypto/rand"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresOperatorAuditActorDirectoryAndFilters(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	auditor := roomTestSession(t, ctx, store, Operator, "operator")
	otherOperator := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")

	for _, grant := range []struct {
		subject    Session
		permission string
	}{
		{auditor, "audit.read"}, {otherOperator, "rooms.read"},
	} {
		key := "audit-" + strings.ToLower(rand.Text())
		roomTestRequest(t, ctx, first, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken,
			fmt.Sprintf(`{"key":%q,"name":"Audit directory fixture","permissions":[%q]}`, key, grant.permission),
			http.StatusCreated, nil)
		roomTestRequest(t, ctx, second, http.MethodPatch, "/v1/admin/accounts/"+grant.subject.ID+"/access", admin.AccessToken,
			fmt.Sprintf(`{"previous":"","template":%q}`, key), http.StatusNoContent, nil)
	}
	const audit = "/v1/admin/audit"
	const actors = audit + "/actors"
	for _, path := range []string{audit, actors} {
		for _, denied := range []Session{otherOperator, player} {
			roomTestRequest(t, ctx, first, http.MethodGet, path, denied.AccessToken, "", http.StatusForbidden, nil)
		}
		roomTestRequest(t, ctx, second, http.MethodGet, path, "", "", http.StatusUnauthorized, nil)
	}
	roomTestRequest(t, ctx, first, http.MethodGet, "/v1/admin/accounts", auditor.AccessToken, "", http.StatusForbidden, nil)

	stem := "Audit " + strings.ToLower(rand.Text()[:8])
	newAccount := func(display string) Account {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: display, Password: rand.Text()}, Operator)
		if err != nil {
			t.Fatal(err)
		}
		return account
	}
	left := newAccount(stem + " Original")
	right := newAccount(stem + " Peer")
	removed := newAccount("Audit removed")
	newAccount(stem + " Without history")
	target := rand.Text()
	anchor := time.Date(2026, time.April, 1, 12, 0, 0, 0, time.UTC)
	event := func(actor, action, subject string, time time.Time) uint64 {
		t.Helper()
		var id uint64
		err := store.db.QueryRowContext(ctx, `INSERT INTO audit_log (id, actor_id, action, target, details, outcome, created_at)
			OVERRIDING SYSTEM VALUE VALUES (9007199254740993 + nextval(pg_get_serial_sequence('audit_log', 'id')),
			$1, $2, $3, '{}', 'success', $4) RETURNING id`, actor, action, subject, time).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	const action = "audit_fixture"
	oldest := event(left.ID, action, target, anchor)
	secondID := event(left.ID, action, target, anchor.Add(time.Minute))
	newest := event(left.ID, action, target, anchor.Add(2*time.Minute))
	event(left.ID, action, target, anchor.Add(-time.Second))
	event(left.ID, action, target, anchor.Add(3*time.Minute))
	event(left.ID, "other_action", target, anchor.Add(time.Minute))
	event(left.ID, action, rand.Text(), anchor.Add(time.Minute))
	event(right.ID, action, target, anchor.Add(time.Minute))
	event(removed.ID, action, target, anchor.Add(time.Minute))
	renamed := stem + " Renamed"
	if _, err := store.db.ExecContext(ctx, "UPDATE accounts SET display_name = $1, role = 'player' WHERE id = $2", renamed, left.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, "DELETE FROM accounts WHERE id = $1", removed.ID); err != nil {
		t.Fatal(err)
	}

	params := url.Values{"search": {strings.ToUpper(stem)}, "limit": {"1"}}
	var one, two auditActorPage
	roomTestRequest(t, ctx, first, http.MethodGet, actors+"?"+params.Encode(), auditor.AccessToken, "", http.StatusOK, &one)
	if len(one.Actors) != 1 || one.Next == "" {
		t.Fatalf("expected the first actor page with a cursor: %+v", one)
	}
	params.Set("after", one.Next)
	roomTestRequest(t, ctx, second, http.MethodGet, actors+"?"+params.Encode(), auditor.AccessToken, "", http.StatusOK, &two)
	expected := []auditActor{{left.ID, renamed}, {right.ID, right.DisplayName}}
	slices.SortFunc(expected, func(a, b auditActor) int { return strings.Compare(a.ID, b.ID) })
	if two.Next != "" || !slices.Equal(append(one.Actors, two.Actors...), expected) {
		t.Fatalf("duplicate, missing or reordered actor after rename and role change: %+v %+v", one, two)
	}
	params.Set("search", "different")
	roomTestRequest(t, ctx, second, http.MethodGet, actors+"?"+params.Encode(), auditor.AccessToken, "", http.StatusBadRequest, nil)
	for _, invalid := range []string{"?after=broken", "?limit=0", "?search=%00", "?search=A&search=B"} {
		roomTestRequest(t, ctx, first, http.MethodGet, actors+invalid, auditor.AccessToken, "", http.StatusBadRequest, nil)
	}
	var deleted auditActorPage
	roomTestRequest(t, ctx, second, http.MethodGet, actors+"?search="+strings.ToLower(removed.ID), auditor.AccessToken, "", http.StatusOK, &deleted)
	if deleted.Next != "" || !slices.Equal(deleted.Actors, []auditActor{{ID: removed.ID}}) {
		t.Fatalf("deleted actor was not searchable by its historical ID: %+v", deleted)
	}
	var empty auditActorPage
	roomTestRequest(t, ctx, second, http.MethodGet, actors+"?search=%25", auditor.AccessToken, "", http.StatusOK, &empty)
	if empty.Actors == nil || len(empty.Actors) != 0 {
		t.Fatalf("literal percent expanded into a search wildcard: %+v", empty)
	}

	filter := url.Values{"actor_id": {left.ID}, "action": {action}, "target": {target}, "limit": {"2"},
		"from": {anchor.Format(time.RFC3339)}, "until": {anchor.Add(3 * time.Minute).Format(time.RFC3339)}}
	var recent, earlier []AuditEvent
	roomTestRequest(t, ctx, first, http.MethodGet, audit+"?"+filter.Encode(), auditor.AccessToken, "", http.StatusOK, &recent)
	if len(recent) != 2 || recent[0].ID != newest || recent[1].ID != secondID || recent[1].Actor != renamed {
		t.Fatalf("combined audit filter failed on first page: %+v", recent)
	}
	var wire []struct {
		ID string `json:"id"`
	}
	roomTestRequest(t, ctx, first, http.MethodGet, audit+"?"+filter.Encode(), auditor.AccessToken, "", http.StatusOK, &wire)
	if len(wire) != 2 || wire[1].ID != strconv.FormatUint(secondID, 10) {
		t.Fatalf("audit cursor lost BIGINT precision in JSON: %+v", wire)
	}
	filter.Set("before", strconv.FormatUint(recent[1].ID, 10))
	roomTestRequest(t, ctx, second, http.MethodGet, audit+"?"+filter.Encode(), auditor.AccessToken, "", http.StatusOK, &earlier)
	if len(earlier) != 1 || earlier[0].ID != oldest || earlier[0].ActorID != left.ID {
		t.Fatalf("continuation changed the action, target, actor or UTC range: %+v", earlier)
	}
}
