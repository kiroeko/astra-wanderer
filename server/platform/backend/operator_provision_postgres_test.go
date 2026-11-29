package backend

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresProvisionAdministrators(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	definitions := []AdministratorDefinition{
		{Username: rand.Text(), DisplayName: " Local root ", Password: rand.Text()},
		{Username: rand.Text(), Email: rand.Text() + "@example.test", DisplayName: "Another root", Password: rand.Text()},
	}
	type result struct {
		accounts []Account
		err      error
	}
	results := make(chan result, 2)
	for _, host := range []*Store{store, peer} {
		go func() {
			accounts, err := host.ProvisionAdministrators(ctx, definitions)
			results <- result{accounts, err}
		}()
	}
	first, second := <-results, <-results
	if first.err != nil || second.err != nil || len(first.accounts) != 2 || len(second.accounts) != 2 {
		t.Fatalf("concurrent provisioning failed: %+v %+v", first, second)
	}
	for i, r := range first.accounts {
		if r != second.accounts[i] || r.Username != strings.ToLower(definitions[i].Username) ||
			r.Email != strings.ToLower(definitions[i].Email) || r.Role != Admin || r.DisplayName != strings.TrimSpace(definitions[i].DisplayName) {
			t.Fatalf("wrong idempotent administrator result: %+v %+v", r, second.accounts[i])
		}
		var stored []byte
		if err := store.db.QueryRowContext(ctx, "SELECT password_hash FROM accounts WHERE id = $1", r.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(stored, []byte(definitions[i].Password)) {
			t.Fatal("administrator password persisted in plaintext")
		}
		session, err := peer.loginOperator(ctx, nil, " "+definitions[i].Username+" ", definitions[i].Password, "")
		if err != nil || session.Account != r {
			t.Fatalf("username login failed: %+v %v", session.Account, err)
		}
		refreshed, err := store.Refresh(ctx, session.RefreshToken)
		if err != nil || refreshed.Account != r {
			t.Fatalf("username refresh failed: %+v %v", refreshed.Account, err)
		}
	}
	emailSession, err := store.loginOperator(ctx, nil, definitions[1].Email, definitions[1].Password, "")
	if err != nil || emailSession.Account != first.accounts[1] {
		t.Fatalf("configured email login failed: %+v %v", emailSession.Account, err)
	}
	if _, err := store.Login(ctx, definitions[0].Username, definitions[0].Password); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a staff username should not be a game credential: %v", err)
	}
	if code, err := identity.StartPasswordReset(ctx, store.db, ""); err != nil || code != "" {
		t.Fatalf("an absent email matched a password recovery account: %q %v", code, err)
	}
	newAccount := AdministratorDefinition{Username: rand.Text(), DisplayName: "New admin", Password: rand.Text()}
	changed := definitions[1]
	changed.Password = rand.Text()
	if _, err := peer.ProvisionAdministrators(ctx, []AdministratorDefinition{newAccount, changed}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepting a different credential for an existing username: %v", err)
	}
	if _, err := store.loginOperator(ctx, nil, newAccount.Username, newAccount.Password, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("a conflict partially provisioned the earlier account: %v", err)
	}
	changed = newAccount
	changed.Email = definitions[1].Email
	if _, err := store.ProvisionAdministrators(ctx, []AdministratorDefinition{changed}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted a second account with the same email: %v", err)
	}
	changed = definitions[0]
	changed.Username = strings.ToLower(changed.Username)
	if _, err := store.ProvisionAdministrators(ctx, []AdministratorDefinition{definitions[0], changed}); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted duplicate case-insensitive usernames in one request: %v", err)
	}
}

func TestPostgresOperatorStaffWithoutEmail(t *testing.T) {
	ctx := t.Context()
	store, peer := testPostgresStore(t), testPostgresStore(t)
	root := AdministratorDefinition{Username: rand.Text(), DisplayName: "Staff issuer", Password: rand.Text()}
	if _, err := store.ProvisionAdministrators(ctx, []AdministratorDefinition{root}); err != nil {
		t.Fatal(err)
	}
	first, second := operatorTestHost(t, store, nil), operatorTestHost(t, peer, nil)
	request := func(host *httptest.Server, method, path, token string, input any, status int, out any) {
		t.Helper()
		var body []byte
		if input != nil {
			var err error
			body, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		roomTestRequest(t, ctx, host, method, path, token, string(body), status, out)
	}
	const login, invitations = "/v1/admin/sessions", "/v1/admin/staff/invitations"
	credential := func(identifier, password string) map[string]string {
		return map[string]string{"identifier": identifier, "password": password}
	}
	var admin Session
	request(second, "POST", login, "", credential(root.Username, root.Password), 201, &admin)
	request(first, "POST", login, "", map[string]string{"email": root.Username, "password": root.Password}, 400, nil)
	invite := staff.InvitationInput{Username: rand.Text(), DisplayName: "Email-free staff", Role: Operator}
	var grant staff.InvitationGrant
	request(first, "POST", invitations, admin.AccessToken, invite, 201, &grant)
	if grant.Invitation.Username != strings.ToLower(invite.Username) || grant.Invitation.Email != "" {
		t.Fatalf("unexpected email-free invitation: %+v", grant.Invitation)
	}
	other := invite
	other.Username = rand.Text()
	request(first, "POST", invitations, admin.AccessToken, other, 201, nil)
	password := rand.Text()
	request(second, "POST", invitations+"/redeem", "", map[string]string{"code": grant.Code, "password": password}, 204, nil)
	var staff Session
	request(second, "POST", login, "", credential(invite.Username, password), 201, &staff)
	if staff.Username != grant.Invitation.Username || staff.Email != "" || staff.Role != Operator {
		t.Fatalf("email-free staff session misidentified: %+v", staff.Account)
	}
	var people operatorAccountDirectory
	request(first, "GET", "/v1/admin/accounts?search="+url.QueryEscape(invite.Username), admin.AccessToken, nil, 200, &people)
	if len(people.Accounts) != 1 || people.Accounts[0].ID != staff.ID {
		t.Fatalf("admin directory did not find the username: %+v", people)
	}
	var reset identity.OperatorPasswordReset
	request(first, "POST", "/v1/admin/accounts/"+staff.ID+"/password-reset", admin.AccessToken, nil, 200, &reset)
	if _, err := peer.Authenticate(ctx, staff.AccessToken); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("previous session survived staff reset: %v", err)
	}
	next := rand.Text()
	request(second, "POST", "/v1/admin/password-reset", "", map[string]string{"code": reset.Code, "password": next}, 204, nil)
	request(first, "POST", login, "", credential(invite.Username, password), 401, nil)
	request(second, "POST", login, "", credential(invite.Username, next), 201, &staff)
}
