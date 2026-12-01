package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
)

func TestPostgresAdministratorOpensPlayableUsernameAccount(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	host := guestTestHost(t, store, func(options *APIOptions) {
		options.Templates = append(options.Templates, CharacterTemplate{
			Key: "locked", Name: "Locked", Initial: json.RawMessage(`{}`), RequiresAcquisition: true,
		})
	})
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	const accounts = "/v1/admin/accounts"
	var choices []CharacterTemplate
	roomTestRequest(t, ctx, host, http.MethodGet, accounts+"/starter-templates", operator.AccessToken, "", 200, &choices)
	if len(choices) != 1 || choices[0].Key != "guest-fixture" || choices[0].Initial != nil {
		t.Fatalf("unexpected starter templates: %+v", choices)
	}

	username, password, key := strings.ToLower(rand.Text()), rand.Text(), rand.Text()
	body := func(template, password string) string {
		encoded, err := json.Marshal(map[string]string{
			"username": strings.ToUpper(username), "password": password, "display_name": "Playtest Pilot",
			"starter_template": template, "reason": "Open a playtest account",
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, moderator.AccessToken, body("guest-fixture", password), 403, nil, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("locked", password), 400, nil, key)
	login := `{"username":"` + username + `","password":"` + password + `"}`
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/sessions", "", login, 401, nil)

	var created, retried playeraccounts.Provisioned
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("guest-fixture", password), 201, &created, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("guest-fixture", password), 201, &retried, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("guest-fixture", rand.Text()), 409, nil, key)
	if created.Account.ID == "" || created.Account.ID != retried.Account.ID || created.Character.ID != retried.Character.ID ||
		created.Account.Username != username || created.Account.Role != Player {
		t.Fatalf("unexpected provisioning result: %+v", created)
	}
	var session Session
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/sessions", "", login, 201, &session)
	var characters []Character
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/characters", session.AccessToken, "", 200, &characters)
	if session.ID != created.Account.ID || len(characters) != 1 || characters[0].ID != created.Character.ID ||
		characters[0].AccountID != session.ID || characters[0].Save.FormatVersion != 1 {
		t.Fatalf("the playtest login did not load its one initialized character: %+v", characters)
	}
	var save struct{ Level int }
	if err := json.Unmarshal(characters[0].Save.Data, &save); err != nil || save.Level != 1 {
		t.Fatalf("expected the selected template's starter save: %+v %v", save, err)
	}
	var auditCount int
	var leaked bool
	err := store.db.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(strpos(details::text, $2) > 0), false)
		FROM audit_log WHERE action = 'create_player_account' AND target = $1`, created.Account.ID, password).Scan(&auditCount, &leaked)
	if err != nil || auditCount != 1 || leaked {
		t.Fatalf("expected one audit without password data: count=%d leaked=%t err=%v", auditCount, leaked, err)
	}
}
