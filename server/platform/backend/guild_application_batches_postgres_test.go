package backend

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	guildhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/guilds"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresPlayerGuildApplicationBatchAtomic(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	owner, member, left, right := player(), player(), player(), player()
	guild, err := store.Guilds.Create(ctx, owner.ID, rand.Text(), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Guilds.Join(ctx, guild.ID, member.ID); err != nil {
		t.Fatal(err)
	}
	setCapacity := func(capacity int) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE guilds SET max_members = $1 WHERE id = $2`, capacity, guild.ID); err != nil {
			t.Fatal(err)
		}
	}
	queue := "/v1/guilds/" + guild.ID + "/applications"
	call := func(host *API, actor Session, method, path string, input any, status int) *httptest.ResponseRecorder {
		t.Helper()
		var data []byte
		if input != nil {
			var err error
			data, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		response := announcementTestRequest(ctx, host, actor.AccessToken, method, path, "", data)
		requireAnnouncementStatus(t, response, status)
		return response
	}
	submit := func(host *API, actor Session) guilds.Application {
		t.Helper()
		response := call(host, actor, http.MethodPost, queue, nil, 200)
		var item guilds.Application
		if err := json.Unmarshal(response.Body.Bytes(), &item); err != nil || item.ID == "" {
			t.Fatalf("invalid application: %+v (%v)", item, err)
		}
		return item
	}
	one, two := submit(first, left), submit(second, right)
	if one.ID > two.ID {
		one, two, left, right = two, one, right, left
	}
	review := func(host *API, actor Session, decision string, status int, ids ...string) {
		t.Helper()
		call(host, actor, http.MethodPatch, queue, guilds.ApplicationDecisionBatch{IDs: ids, Decision: decision}, status)
	}
	assertState := func(item guilds.Application, want string) {
		t.Helper()
		var state string
		if err := peer.db.QueryRowContext(ctx, `SELECT state FROM guild_applications WHERE id = $1`, item.ID).Scan(&state); err != nil || state != want {
			t.Fatalf("application state %q, want %q (%v)", state, want, err)
		}
	}
	assertNoPartialAdmission := func() {
		t.Helper()
		var size, notices int
		err := peer.db.QueryRowContext(ctx, `SELECT
			(SELECT COUNT(*) FROM guild_members WHERE guild_id = $1),
			(SELECT COUNT(*) FROM notifications WHERE kind = 'guild_application_approved' AND account_id IN ($2, $3))`,
			guild.ID, left.ID, right.ID).Scan(&size, &notices)
		if err != nil || size != 2 || notices != 0 {
			t.Fatalf("failed batch left a membership or decision notice: %d, %d (%v)", size, notices, err)
		}
	}
	review(first, member, "approve", 403, one.ID, two.ID)
	review(second, owner, "approve", 400)
	review(second, owner, "promote", 400, one.ID)
	tooMany := make([]string, guilds.MaxMembers+1)
	for i := range tooMany {
		tooMany[i] = one.ID
	}
	review(second, owner, "approve", 400, tooMany...)
	call(first, owner, http.MethodPatch, queue+"/"+two.ID, map[string]string{"decision": "reject"}, 204)
	// Canonical ordering makes the incompatible terminal row the second decision.
	// Approval and inbox delivery on the preceding row must roll back together.
	review(second, owner, "approve", 409, two.ID, one.ID)
	assertState(one, "pending")
	assertState(two, "rejected")
	assertNoPartialAdmission()

	two = submit(second, right)
	setCapacity(3)
	review(first, owner, "approve", 409, one.ID, two.ID)
	assertState(one, "pending")
	assertState(two, "pending")
	assertNoPartialAdmission()
	setCapacity(4)
	call(second, owner, http.MethodPatch, queue+"/"+one.ID, map[string]string{"decision": "approve"}, 204)
	review(first, owner, "approve", 204, two.ID, one.ID, two.ID)
	review(second, owner, "approve", 204, one.ID, two.ID)
	assertState(one, "approved")
	assertState(two, "approved")
	checkGuildApplicationNotice(t, peer, left.ID, "guild_application_approved", one)
	checkGuildApplicationNotice(t, peer, right.ID, "guild_application_approved", two)
}

func TestPostgresOperatorGuildApplicationBatchReceipts(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := announcementTestAPI(t, store), announcementTestAPI(t, peer)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	owner, free, occupied, laterBanned := player(), player(), player(), player()
	if free.ID > occupied.ID {
		free, occupied = occupied, free
	}
	guild, err := store.Guilds.Create(ctx, owner.ID, rand.Text(), false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := peer.Guilds.Create(ctx, occupied.ID, rand.Text(), false); err != nil {
		t.Fatal(err)
	}
	queue := "/v1/admin/guilds/" + guild.ID + "/applications"
	call := func(host *API, actor Session, method, path, key string, input any, status int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		response := announcementTestRequest(ctx, host, actor.AccessToken, method, path, key, data)
		requireAnnouncementStatus(t, response, status)
		return response
	}
	const reason = "核对这批申请"
	submission := func(host *API, actor Session, key string, status int, ids ...string) *httptest.ResponseRecorder {
		t.Helper()
		return call(host, actor, http.MethodPost, queue+"/batch", key, map[string]any{"account_ids": ids, "reason": reason}, status)
	}
	submission(first, moderator, "moderator", 403, free.ID)
	submission(first, operator, "", 400, free.ID)
	submission(second, operator, "submit-batch", 409, occupied.ID, free.ID)
	var pending, notices int
	err = store.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM guild_applications WHERE guild_id = $1),
		(SELECT COUNT(*) FROM notifications WHERE account_id = $2 AND kind = 'guild_application')`, guild.ID, owner.ID).
		Scan(&pending, &notices)
	if err != nil || pending != 0 || notices != 0 {
		t.Fatalf("late submission failure left a pending application or notice: %d, %d (%v)", pending, notices, err)
	}
	// The failed transaction did not consume the request key; try a valid set.
	created := submission(second, operator, "submit-batch", 200, laterBanned.ID, free.ID, free.ID)
	var receipt guildhttp.ApplicationSubmissionBatch
	if err := json.Unmarshal(created.Body.Bytes(), &receipt); err != nil || len(receipt.Applications) != 2 ||
		receipt.Applications[0].AccountID >= receipt.Applications[1].AccountID {
		t.Fatalf("expected normalized submission ordering: %+v (%v)", receipt, err)
	}
	prior := submission(first, operator, "submit-batch", 200, free.ID, laterBanned.ID)
	if prior.Body.String() != created.Body.String() {
		t.Fatalf("reordered request failed to return original submission receipt: %s", prior.Body)
	}
	submission(second, operator, "submit-batch", 409, free.ID)
	if _, err := peer.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + INTERVAL '1 hour' WHERE id = $1`, laterBanned.ID); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, 2)
	for _, application := range receipt.Applications {
		ids = append(ids, application.ID)
	}
	decision := func(host *API, key, verb string, status int, ids ...string) {
		t.Helper()
		call(host, operator, http.MethodPatch, queue, key,
			map[string]any{"application_ids": ids, "decision": verb, "reason": reason}, status)
	}
	decision(first, "reject-batch", "approve", 403, ids...)
	decision(first, "reject-batch", "reject", 204, ids[1], ids[0], ids[1])
	decision(second, "reject-batch", "reject", 204, ids[0], ids[1])
	decision(second, "reject-batch", "reject", 409, ids[0])
	for _, item := range receipt.Applications {
		checkGuildApplicationNotice(t, peer, item.AccountID, "guild_application_rejected", item)
	}
	var auditCount int
	var decisionIDs []byte
	err = peer.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE target = $1 AND actor_id = $2
		AND action IN ('submit_guild_applications', 'decide_guild_applications')`, guild.ID, operator.ID).Scan(&auditCount)
	if err != nil || auditCount != 2 {
		t.Fatalf("want one audit per successful batch, got %d (%v)", auditCount, err)
	}
	err = peer.db.QueryRowContext(ctx, `SELECT details->'change'->'application_ids' FROM audit_log
		WHERE target = $1 AND actor_id = $2 AND action = 'decide_guild_applications'`, guild.ID, operator.ID).Scan(&decisionIDs)
	var normalized []string
	slices.Sort(ids)
	if err != nil || json.Unmarshal(decisionIDs, &normalized) != nil || !slices.Equal(ids, normalized) {
		t.Fatalf("decision audit did not contain canonical IDs: %s (%v)", strings.TrimSpace(string(decisionIDs)), err)
	}
}
