package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/guilds"
)

func TestPostgresPlayerGuildApplications(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	owner, officer, member, applicant, another, otherOwner := player(), player(), player(), player(), player(), player()
	guild, err := store.Guilds.Create(ctx, owner.ID, "Review "+rand.Text()[:12], false)
	if err != nil {
		t.Fatal(err)
	}
	other, err := peer.Guilds.Create(ctx, otherOwner.ID, "Other "+rand.Text()[:12], false)
	if err != nil {
		t.Fatal(err)
	}
	for _, invited := range []Session{officer, member} {
		if err := store.Guilds.Invite(ctx, guild.ID, owner.ID, invited.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := peer.Guilds.Join(ctx, guild.ID, invited.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.Guilds.EditMember(ctx, guild.ID, owner.ID, officer.ID, "officer"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE guilds SET max_members = 4 WHERE id = $1`, guild.ID); err != nil {
		t.Fatal(err)
	}
	path := "/v1/guilds/" + guild.ID
	queue := path + "/applications"
	otherQueue := "/v1/guilds/" + other.ID + "/applications"
	const own = "/v1/guilds/applications"
	call := func(host *httptest.Server, actor Session, method, endpoint, body string, status int, out any) {
		t.Helper()
		roomTestRequest(t, ctx, host, method, endpoint, actor.AccessToken, body, status, out)
	}
	apply := func(host *httptest.Server, actor Session, endpoint string) guilds.Application {
		t.Helper()
		var item guilds.Application
		call(host, actor, http.MethodPost, endpoint, "", 200, &item)
		if item.ID == "" || item.State != "pending" || item.AccountID != actor.ID || item.DisplayName != actor.DisplayName ||
			item.CreatedAt.IsZero() || item.DecidedAt != nil {
			t.Fatalf("unexpected pending application: %+v", item)
		}
		return item
	}
	approve := `{"decision":"approve"}`
	reject := `{"decision":"reject"}`
	original := apply(first, applicant, queue)
	if original.GuildID != guild.ID || original.GuildName != guild.Name {
		t.Fatalf("application does not contain guild context: %+v", original)
	}
	if replay := apply(second, applicant, queue); replay.ID != original.ID || !replay.CreatedAt.Equal(original.CreatedAt) {
		t.Fatalf("repeat created another application: %+v", replay)
	}
	checkGuildApplicationNotice(t, peer, owner.ID, "guild_application", original)
	checkGuildApplicationNotice(t, store, officer.ID, "guild_application", original)
	call(second, applicant, http.MethodPost, path+"/join", "", 403, nil)
	chat := "/v1/chat/guild/" + guild.ID
	call(first, applicant, http.MethodGet, chat, "", 403, nil)
	call(first, member, http.MethodGet, queue, "", 403, nil)
	call(second, member, http.MethodPatch, queue+"/"+original.ID, approve, 403, nil)
	call(first, member, http.MethodPost, queue, "", 409, nil)
	call(second, another, http.MethodDelete, queue+"/"+original.ID, "", 404, nil)

	competing := apply(first, another, queue)
	otherApplication := apply(second, applicant, otherQueue)
	for _, listing := range []struct {
		actor    Session
		endpoint string
	}{
		{actor: officer, endpoint: queue},
		{actor: applicant, endpoint: own},
	} {
		var recent guilds.ApplicationPage
		call(first, listing.actor, http.MethodGet, listing.endpoint+"?limit=1", "", 200, &recent)
		if len(recent.Applications) != 1 || recent.NextCursor == "" {
			t.Fatalf("first page should continue: %+v", recent)
		}
		query := "?limit=1&after=" + url.QueryEscape(recent.NextCursor)
		var next guilds.ApplicationPage
		call(second, listing.actor, http.MethodGet, listing.endpoint+query, "", 200, &next)
		if len(next.Applications) != 1 || next.NextCursor != "" || next.Applications[0].ID == recent.Applications[0].ID {
			t.Fatalf("second page repeated a row or missed its end: %+v", next)
		}
		call(second, another, http.MethodGet, own+query, "", 400, nil)
	}

	originalPath := queue + "/" + original.ID
	call(first, applicant, http.MethodDelete, originalPath, "", 204, nil)
	retry := apply(second, applicant, queue)
	if retry.ID == original.ID {
		t.Fatal("a repeat application reused a withdrawn identity")
	}
	call(first, applicant, http.MethodDelete, originalPath, "", 204, nil)
	call(second, officer, http.MethodPatch, originalPath, approve, 409, nil)
	retryPath := queue + "/" + retry.ID
	call(first, officer, http.MethodPatch, retryPath, reject, 204, nil)
	call(second, owner, http.MethodPatch, retryPath, reject, 204, nil)
	call(first, owner, http.MethodPatch, retryPath, approve, 409, nil)
	checkGuildApplicationNotice(t, peer, applicant.ID, "guild_application_rejected", retry)
	approved := apply(second, applicant, queue)
	approvePath := queue + "/" + approved.ID
	call(first, officer, http.MethodPatch, approvePath, approve, 204, nil)
	call(second, owner, http.MethodPatch, approvePath, approve, 204, nil)
	checkGuildApplicationNotice(t, peer, applicant.ID, "guild_application_approved", approved)
	call(first, applicant, http.MethodGet, chat, "", 200, nil)
	call(second, otherOwner, http.MethodPatch, otherQueue+"/"+otherApplication.ID, approve, 409, nil)
	var pending guilds.ApplicationPage
	call(second, applicant, http.MethodGet, own, "", 200, &pending)
	if pending.Applications == nil || len(pending.Applications) != 0 {
		t.Fatalf("admission left old application requests pending: %+v", pending)
	}
	call(first, owner, http.MethodPatch, queue+"/"+competing.ID, approve, 409, nil)
	if _, err := store.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp() + INTERVAL '1 hour' WHERE id = $1`, another.ID); err != nil {
		t.Fatal(err)
	}
	call(second, officer, http.MethodPatch, queue+"/"+competing.ID, approve, 403, nil)
	call(first, owner, http.MethodGet, queue, "", 200, &pending)
	if len(pending.Applications) != 1 || pending.Applications[0].ID != competing.ID {
		t.Fatalf("failed admission should keep the last request pending: %+v", pending)
	}
	call(second, officer, http.MethodPatch, queue+"/"+competing.ID, reject, 204, nil)
	checkGuildApplicationNotice(t, peer, another.ID, "guild_application_rejected", competing)
}

func checkGuildApplicationNotice(t *testing.T, store *Store, account, kind string, item guilds.Application) {
	t.Helper()
	notices, err := store.Notifications(t.Context(), account, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	state := item.State
	switch kind {
	case "guild_application_approved":
		state = "approved"
	case "guild_application_rejected":
		state = "rejected"
	}
	found := 0
	for _, notice := range notices {
		if notice.Kind != kind {
			continue
		}
		var payload struct {
			Version int               `json:"format_version"`
			Data    map[string]string `json:"data"`
		}
		if err := json.Unmarshal(notice.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Data["application_id"] != item.ID {
			continue
		}
		found++
		if payload.Version != 1 || payload.Data["guild_id"] != item.GuildID || payload.Data["guild_name"] != item.GuildName ||
			payload.Data["account_id"] != item.AccountID || payload.Data["display_name"] != item.DisplayName || payload.Data["state"] != state {
			t.Fatalf("unexpected guild application notice: %s", notice.Data)
		}
	}
	if found != 1 {
		t.Fatalf("want one %s notice after retries, got %d", kind, found)
	}
}

func TestPostgresGuildApplicationConcurrentAdmission(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	player := func() Session { return roomTestSession(t, ctx, store, Player, "game") }
	owner, officer, first, second := player(), player(), player(), player()
	guild, err := store.Guilds.Create(ctx, owner.ID, "Concurrent "+rand.Text()[:12], true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Guilds.Join(ctx, guild.ID, officer.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.Guilds.EditMember(ctx, guild.ID, owner.ID, officer.ID, "officer"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE guilds SET max_members = 3 WHERE id = $1`, guild.ID); err != nil {
		t.Fatal(err)
	}
	apply := func(callContext context.Context, host *Store, applicant string) (guilds.Application, error) {
		return InTx(callContext, host, func(tx *sql.Tx) (guilds.Application, error) {
			if err := lockAccounts(callContext, tx, applicant); err != nil {
				return guilds.Application{}, err
			}
			if _, err := guilds.LockTx(callContext, tx, guild.ID); err != nil {
				return guilds.Application{}, err
			}
			return host.Guilds.SubmitApplicationTx(callContext, tx, guild.ID, applicant)
		})
	}

	// Inviting members holds a reviewer account before requesting the guild
	// lock. The notification FK must not wait for that held account lock.
	ownerTx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ownerTx.Rollback()
	if err := lockAccounts(ctx, ownerTx, owner.ID); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	one, err := apply(bounded, peer, first.ID)
	if err != nil {
		t.Fatalf("reviewer account lock blocked application notification: %v", err)
	}
	if err := ownerTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	two, err := apply(ctx, store, second.ID)
	if err != nil {
		t.Fatal(err)
	}

	start, results := make(chan struct{}), make(chan error, 2)
	for _, review := range []struct {
		host  *Store
		actor string
		id    string
	}{{store, owner.ID, one.ID}, {peer, officer.ID, two.ID}} {
		go func() {
			<-start
			results <- review.host.Guilds.ReviewApplication(ctx, review.actor, guild.ID, review.id, "approve")
		}()
	}
	close(start)
	left, right := <-results, <-results
	if !(left == nil && errors.Is(right, guilds.ErrConflict) || right == nil && errors.Is(left, guilds.ErrConflict)) {
		t.Fatalf("exactly one application should fill the final seat: %v and %v", left, right)
	}
	var size, approved, pending int
	err = peer.db.QueryRowContext(ctx, `SELECT
		(SELECT COUNT(*) FROM guild_members WHERE guild_id = $1),
		COUNT(*) FILTER (WHERE state = 'approved'), COUNT(*) FILTER (WHERE state = 'pending')
		FROM guild_applications WHERE guild_id = $1`, guild.ID).Scan(&size, &approved, &pending)
	if err != nil || size != 3 || approved != 1 || pending != 1 {
		t.Fatalf("unexpected roster and request state: size %d, approved %d, pending %d (%v)", size, approved, pending, err)
	}
}
