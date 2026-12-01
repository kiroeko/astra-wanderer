package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorACLAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	peer, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	newLogin := func(role Role) (Account, Session, Session) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "ACL fixture", Password: password}, role)
		if err != nil {
			t.Fatal(err)
		}
		operator, err := peer.login(ctx, username, password, "operator")
		if err != nil {
			t.Fatal(err)
		}
		game, err := store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return account, operator, game
	}
	admin, adminSession, adminGame := newLogin(Admin)
	moderator, staffSession, _ := newLogin(Moderator)
	_, operator, _ := newLogin(Operator)
	request := func(host *httptest.Server, method, path, bearer string, body any, status int, output any) {
		t.Helper()
		var payload []byte
		if body != nil {
			var err error
			payload, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		roomTestRequest(t, ctx, host, method, path, bearer, string(payload), status, output)
	}
	const templates = "/v1/admin/acl/templates"
	const chat = "/v1/admin/chat"
	message, err := store.sendChat(ctx, adminGame.Identity, chatChannel{scope: "world", key: "global"}, rand.Text(), "ACL fixture message")
	if err != nil {
		t.Fatal(err)
	}
	removeMessage := func(status int) {
		t.Helper()
		data := `{"scope":"world","channel":"global","ids":["` + strconv.FormatUint(message.ID, 10) + `"],"reason":"ACL fixture"}`
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, second.URL+chat+"/removals", strings.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+staffSession.AccessToken)
		req.Header.Set("Idempotency-Key", rand.Text())
		response, err := second.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			t.Fatalf("chat removal returned %d, want %d", response.StatusCode, status)
		}
	}
	const accessPath = "/v1/admin/access"
	var profile staff.Access
	request(first, "GET", accessPath, staffSession.AccessToken, nil, 200, &profile)
	if profile.Template != "" || !slices.Contains(profile.Permissions, "accounts.read") || slices.Contains(profile.Permissions, "audit.read") {
		t.Fatalf("unexpected default permissions: %+v", profile)
	}
	request(first, "GET", templates, staffSession.AccessToken, nil, 403, nil)
	request(first, "GET", accessPath, adminGame.AccessToken, nil, 403, nil)
	request(second, "GET", chat, staffSession.AccessToken, nil, 200, nil)
	key := "acl-" + strings.ToLower(rand.Text())
	input := staff.Template{Key: key, Name: "Chat subset", Description: "Reader", Permissions: []string{"chat.read", "audit.read"}}
	request(first, "POST", templates, adminGame.AccessToken, input, 403, nil)
	request(first, "POST", templates, operator.AccessToken, input, 403, nil)
	bad := input
	bad.Permissions = []string{"acl.manage"}
	request(first, "POST", templates, adminSession.AccessToken, bad, 400, nil)
	var item staff.Template
	request(first, "POST", templates, adminSession.AccessToken, input, 201, &item)
	request(second, "POST", templates, adminSession.AccessToken, input, 409, nil)
	var page staff.TemplatePage
	request(second, "GET", templates, adminSession.AccessToken, nil, 200, &page)
	if !slices.ContainsFunc(page.Templates, func(entry staff.Template) bool { return entry.Key == key && entry.Revision == item.Revision }) {
		t.Fatal("second host did not list the new template and its revision")
	}
	bind := map[string]string{"previous": "", "template": key}
	accountPath := "/v1/admin/accounts/" + moderator.ID + "/access"
	request(first, "PATCH", "/v1/admin/accounts/"+admin.ID+"/access", adminSession.AccessToken, bind, 403, nil)
	constraint := "acl_assignment_fixture_" + strings.ToLower(rand.Text())
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s
        CHECK (action <> 'assign_operator_acl' OR target <> '%s')`, constraint, moderator.ID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		work, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if _, err := peer.db.ExecContext(work, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Error(err)
		}
	})
	request(first, "PATCH", accountPath, adminSession.AccessToken, bind, 500, nil)
	request(second, "GET", accessPath, staffSession.AccessToken, nil, 200, &profile)
	if profile.Template != "" || !profile.Allows("accounts.read") {
		t.Fatalf("the other host observed an assignment whose audit failed: %+v", profile)
	}
	if _, err := peer.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	request(second, "PATCH", accountPath, adminSession.AccessToken, bind, 204, nil)
	request(first, "PATCH", accountPath, adminSession.AccessToken, bind, 409, nil)
	request(first, "GET", accessPath, staffSession.AccessToken, nil, 200, &profile)
	if profile.Template != key || !slices.Equal(profile.Permissions, []string{"chat.read"}) {
		t.Fatalf("template failed to intersect with the ceiling of the role: %+v", profile)
	}
	request(first, "GET", "/v1/admin/accounts", staffSession.AccessToken, nil, 403, nil)
	request(second, "GET", chat, staffSession.AccessToken, nil, 200, nil)
	removeMessage(403)
	request(first, "DELETE", templates+"/"+key+"?revision="+item.Revision, adminSession.AccessToken, nil, 409, nil)
	input.Revision, input.Permissions = item.Revision, []string{"chat.delete"}
	request(first, "PUT", templates+"/"+key, adminSession.AccessToken, input, 200, &item)
	request(second, "PUT", templates+"/"+key, adminSession.AccessToken, input, 409, nil)
	request(second, "GET", chat, staffSession.AccessToken, nil, 403, nil)
	removeMessage(200)
	request(second, "PATCH", accountPath, adminSession.AccessToken, map[string]string{"previous": key, "template": ""}, 204, nil)
	request(first, "GET", chat, staffSession.AccessToken, nil, 200, nil)
	request(first, "DELETE", templates+"/"+key+"?revision="+input.Revision, adminSession.AccessToken, nil, 409, nil)
	request(first, "DELETE", templates+"/"+key+"?revision="+item.Revision, adminSession.AccessToken, nil, 204, nil)
	request(second, "PATCH", accountPath, adminSession.AccessToken, bind, 404, nil)
	request(first, "DELETE", "/v1/admin/sessions/current", staffSession.AccessToken, nil, 204, nil)
	request(second, "GET", accessPath, staffSession.AccessToken, nil, 401, nil)
	var audited int
	err = peer.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_log WHERE actor_id = $1 AND outcome = 'success'
		AND action IN ('create_operator_acl', 'update_operator_acl', 'delete_operator_acl', 'assign_operator_acl')`, admin.ID).Scan(&audited)
	if err != nil || audited != 5 {
		t.Fatalf("unexpected committed ACL audit records: %d (%v)", audited, err)
	}
}
