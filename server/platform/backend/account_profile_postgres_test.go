package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type accountProfileFixture struct {
	ID              string `json:"id"`
	AccountID       string `json:"account_id"`
	DisplayName     string `json:"display_name"`
	Email           string `json:"email"`
	ProfileRevision string `json:"profile_revision"`
}

func TestPostgresAccountProfileWritersShareRevision(t *testing.T) {
	left, right := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	entry, worker := operatorTestHost(t, left, nil), operatorTestHost(t, right, nil)
	player := roomTestSession(t, ctx, left, Player, "game")
	admin := roomTestSession(t, ctx, left, Admin, "operator")
	staffSession := roomTestSession(t, ctx, left, Operator, "operator")
	moderator := roomTestSession(t, ctx, right, Moderator, "operator")

	templateKey := strings.ToLower(rand.Text())
	guestTestRequest(t, ctx, entry, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken, staff.Template{
		Key: templateKey, Name: "Player names only", Permissions: []string{"accounts.read", "accounts.profile.write"},
	}, http.StatusCreated, nil)
	guestTestRequest(t, ctx, worker, http.MethodPatch, "/v1/admin/accounts/"+staffSession.ID+"/access", admin.AccessToken,
		map[string]string{"previous": "", "template": templateKey}, http.StatusNoContent, nil)

	const selfPath = "/v1/accounts/me"
	detailPath := "/v1/admin/accounts/" + player.ID
	read := func(host *httptest.Server) accountProfileFixture {
		t.Helper()
		var profile accountProfileFixture
		guestTestRequest(t, ctx, host, http.MethodGet, selfPath, player.AccessToken, nil, http.StatusOK, &profile)
		return profile
	}
	initial := read(entry)
	var detail struct {
		Account accountProfileFixture `json:"account"`
	}
	guestTestRequest(t, ctx, worker, http.MethodGet, detailPath, staffSession.AccessToken, nil, http.StatusOK, &detail)
	if initial.ID != player.ID || initial.Email != "" || initial.ProfileRevision == "" ||
		detail.Account.ID != player.ID || detail.Account.ProfileRevision != initial.ProfileRevision || detail.Account.Email != "" {
		t.Fatal("the two profile readers disagree on identity, field access or revision")
	}
	patch := func(host *httptest.Server, path, token, key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, http.MethodPatch, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		res := httptest.NewRecorder()
		host.Config.Handler.ServeHTTP(res, req)
		return res
	}
	payload := func(display, revision, reason string) string {
		body := map[string]string{"display_name": display, "revision": revision}
		if reason != "" {
			body["reason"] = reason
		}
		data, _ := json.Marshal(body)
		return string(data)
	}
	require := func(response *httptest.ResponseRecorder, want int) accountProfileFixture {
		t.Helper()
		if response.Code != want {
			t.Fatalf("profile update returned HTTP %d, want %d: %s", response.Code, want, response.Body)
		}
		var profile accountProfileFixture
		if want == http.StatusOK {
			if err := json.Unmarshal(response.Body.Bytes(), &profile); err != nil {
				t.Fatal(err)
			}
		}
		return profile
	}
	operatorPath := detailPath + "/profile"
	input := payload("更名后的旅人", initial.ProfileRevision, "Approved display-name correction")
	require(patch(worker, operatorPath, player.AccessToken, rand.Text(), input), http.StatusForbidden)
	require(patch(worker, operatorPath, moderator.AccessToken, rand.Text(), input), http.StatusForbidden)
	require(patch(worker, "/v1/admin/accounts/"+staffSession.ID+"/profile", staffSession.AccessToken, rand.Text(), input), http.StatusForbidden)
	require(patch(worker, operatorPath, staffSession.AccessToken, "", input), http.StatusBadRequest)
	require(patch(worker, operatorPath, staffSession.AccessToken, rand.Text(),
		`{"display_name":"Only a name","revision":"`+initial.ProfileRevision+`","reason":"Work item","email":"other@example.test"}`),
		http.StatusBadRequest)
	require(patch(entry, selfPath, player.AccessToken, "", payload(strings.Repeat("旅", 33), initial.ProfileRevision, "")),
		http.StatusBadRequest)

	start := make(chan struct{})
	outcomes := make(chan *httptest.ResponseRecorder, 2)
	go func() {
		<-start
		outcomes <- patch(entry, selfPath, player.AccessToken, "", payload("玩家新昵称", initial.ProfileRevision, ""))
	}()
	go func() {
		<-start
		outcomes <- patch(worker, operatorPath, staffSession.AccessToken, rand.Text(), input)
	}()
	close(start)
	var winner accountProfileFixture
	writes, conflicts := 0, 0
	for range 2 {
		response := <-outcomes
		if response.Code == http.StatusConflict {
			conflicts++
			continue
		}
		winner = require(response, http.StatusOK)
		writes++
	}
	current := read(worker)
	if writes != 1 || conflicts != 1 || current.ProfileRevision != winner.ProfileRevision ||
		current.DisplayName != winner.DisplayName || current.ProfileRevision == initial.ProfileRevision || current.Email != initial.Email {
		t.Fatalf("concurrent edits did not produce one committed profile and one conflict: %d / %d", writes, conflicts)
	}

	const approvedReason = "Approved display-name correction"
	key := rand.Text()
	approved := payload("玩家支持", current.ProfileRevision, approvedReason)
	written := require(patch(worker, operatorPath, staffSession.AccessToken, key, approved), http.StatusOK)
	if written.AccountID != player.ID || written.Email != "" || written.DisplayName != "玩家支持" ||
		written.ProfileRevision == current.ProfileRevision {
		t.Fatal("operator response exposed identity or lost the new display name or revision")
	}
	if _, err := left.MultiUpdate(ctx, MultiUpdateRequest{
		RequestKey: rand.Text(),
		Profiles:   []AccountDisplayNameUpdate{{AccountID: player.ID, DisplayName: "Trusted system rename"}},
	}); err != nil {
		t.Fatal(err)
	}
	trusted := read(entry)
	if trusted.DisplayName != "Trusted system rename" || trusted.ProfileRevision == written.ProfileRevision {
		t.Fatal("trusted write did not advance the public profile revision")
	}
	require(patch(entry, selfPath, player.AccessToken, "", payload("Old player form", written.ProfileRevision, "")), http.StatusConflict)
	if replay := require(patch(entry, operatorPath, staffSession.AccessToken, key, approved), http.StatusOK); replay != written {
		t.Fatal("retry returned a different operator receipt")
	}
	require(patch(entry, operatorPath, staffSession.AccessToken, key, payload("Changed request", current.ProfileRevision, approvedReason)),
		http.StatusConflict)
	unchanged := require(patch(worker, selfPath, player.AccessToken, "", payload(trusted.DisplayName, trusted.ProfileRevision, "")), http.StatusOK)
	if unchanged != trusted || read(entry) != trusted {
		t.Fatal("a retry or same-name update changed the profile or its identity")
	}
	var count int
	var reason string
	err := left.db.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(details->>'reason'), '') FROM audit_log
		WHERE actor_id = $1 AND target = $2 AND outcome = 'success' AND details->>'request_key' = $3`,
		staffSession.ID, player.ID, key).Scan(&count, &reason)
	if err != nil || count != 1 || reason != approvedReason {
		t.Fatalf("operator replay lost or duplicated its audit: %d (%v)", count, err)
	}
}
