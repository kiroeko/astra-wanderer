package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresAdministratorOpensPlayableUsernameAccount(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	host := guestTestHost(t, store, func(options *APIOptions) {
		starter := options.Templates[0]
		options.InitializePlayer = func(ctx context.Context, tx *sql.Tx, account Account) (characters.Profile, error) {
			character, err := characters.Create(ctx, tx, account.ID, account.DisplayName, starter.Key, starter.Initial)
			if err == nil && account.DisplayName == "Broken initialization" {
				err = ErrInvalid
			}
			return character, err
		}
	})
	operator := roomTestSession(t, ctx, store, Admin, "operator")
	moderator := roomTestSession(t, ctx, store, Moderator, "operator")
	const accounts = "/v1/admin/accounts"
	username, password, key := strings.ToLower(rand.Text()), rand.Text(), rand.Text()
	body := func(name, password string) string {
		encoded, err := json.Marshal(map[string]string{
			"username": strings.ToUpper(username), "password": password, "display_name": name,
			"reason": "Open a playtest account",
		})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, moderator.AccessToken, body("Playtest Pilot", password), 403, nil, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("Broken initialization", password), 400, nil, key)
	login := `{"username":"` + username + `","password":"` + password + `"}`
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/sessions", "", login, 401, nil)

	var created, retried playeraccounts.Provisioned
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("Playtest Pilot", password), 201, &created, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("Playtest Pilot", password), 201, &retried, key)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts, operator.AccessToken, body("Playtest Pilot", rand.Text()), 409, nil, key)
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
	newPassword, resetKey := rand.Text(), rand.Text()
	reset := func(password string) string {
		encoded, err := json.Marshal(map[string]string{"password": password, "reason": "Recover the playtest account"})
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	path := accounts + "/" + created.Account.ID + "/player-password"
	roomTestRequest(t, ctx, host, http.MethodPost, path, moderator.AccessToken, reset(newPassword), 403, nil, resetKey)
	roomTestRequest(t, ctx, host, http.MethodPost, accounts+"/"+moderator.ID+"/player-password", operator.AccessToken, reset(newPassword), 403, nil, resetKey)
	roomTestRequest(t, ctx, host, http.MethodPost, path, operator.AccessToken, reset(newPassword), 204, nil, resetKey)
	var accessRevoked bool
	if err := store.db.QueryRowContext(ctx, `SELECT room_access_revoked FROM auth_sessions WHERE id=$1`, session.SessionID).Scan(&accessRevoked); err != nil || !accessRevoked {
		t.Fatalf("the previous session still has room access: revoked=%t err=%v", accessRevoked, err)
	}
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/characters", session.AccessToken, "", 401, nil)
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/sessions", "", login, 401, nil)
	roomTestRequest(t, ctx, host, http.MethodPost, "/v1/sessions", "", strings.Replace(login, password, newPassword, 1), 201, &session)
	roomTestRequest(t, ctx, host, http.MethodPost, path, operator.AccessToken, reset(newPassword), 204, nil, resetKey)
	roomTestRequest(t, ctx, host, http.MethodPost, path, operator.AccessToken, reset(rand.Text()), 409, nil, resetKey)
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/characters", session.AccessToken, "", 200, &characters)
	if session.ID != created.Account.ID || len(characters) != 1 || characters[0].ID != created.Character.ID {
		t.Fatalf("password reset changed the account or save: %+v", characters)
	}
	err = store.db.QueryRowContext(ctx, `SELECT count(*), COALESCE(bool_or(strpos(details::text, $2) > 0), false)
		FROM audit_log WHERE action = 'reset_player_password' AND target = $1`, created.Account.ID, newPassword).Scan(&auditCount, &leaked)
	if err != nil || auditCount != 1 || leaked {
		t.Fatalf("expected one reset audit without password data: count=%d leaked=%t err=%v", auditCount, leaked, err)
	}
}
