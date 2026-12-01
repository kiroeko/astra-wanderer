package backend

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorInvitationsAndRevocationAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	peer, err := OpenStore(ctx, os.Getenv("ASTRA_TEST_POSTGRES_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { peer.Close() })
	var key [32]byte
	rand.Read(key[:])
	mfa, err := NewOperatorMFA(key[:])
	if err != nil {
		t.Fatal(err)
	}
	first, second, withoutKey := operatorTestHost(t, store, mfa), operatorTestHost(t, peer, mfa), operatorTestHost(t, peer, nil)
	address := func() string { return strings.ToLower(rand.Text()) + "@example.test" }
	admin, adminPassword := rand.Text(), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: admin, DisplayName: "Staff admin", Password: adminPassword}, Admin); err != nil {
		t.Fatal(err)
	}
	adminSession, err := store.login(ctx, admin, adminPassword, "operator")
	if err != nil {
		t.Fatal(err)
	}
	adminGame, err := store.Login(ctx, admin, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	request := func(host *httptest.Server, method, path, token string, value any, status int, output any) {
		t.Helper()
		var raw []byte
		if value != nil {
			var err error
			raw, err = json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
		}
		roomTestRequest(t, ctx, host, method, path, token, string(raw), status, output)
	}
	const staffPath = "/v1/admin/staff"
	const invites = staffPath + "/invitations"
	const redeem = invites + "/redeem"
	const login = "/v1/admin/sessions"
	const enrollment = "/v1/admin/mfa/enrollment"
	const templates = "/v1/admin/acl/templates"
	template := staff.Template{Key: strings.ToLower(rand.Text()), Name: "Read chat", Permissions: []string{"chat.read"}}
	request(first, "POST", templates, adminSession.AccessToken, template, 201, &template)
	input := staff.InvitationInput{Username: rand.Text(), Email: strings.ToUpper(address()), DisplayName: "Invited staff", Role: Moderator,
		Template: template.Key, MFARequired: true}
	request(first, "POST", invites, adminGame.AccessToken, input, 403, nil)
	request(withoutKey, "POST", invites, adminSession.AccessToken, input, 503, nil)
	invalid := input
	invalid.Role = Admin
	request(first, "POST", invites, adminSession.AccessToken, invalid, 400, nil)
	var old, pending staff.InvitationGrant
	request(first, "POST", invites, adminSession.AccessToken, input, 201, &old)
	request(second, "POST", invites, adminSession.AccessToken, input, 201, &pending)
	if old.Invitation.ID == pending.Invitation.ID || old.Code == pending.Code || pending.Invitation.Email != strings.ToLower(input.Email) ||
		pending.Invitation.Username != strings.ToLower(input.Username) {
		t.Fatal("reissue must replace code and reference and normalize email")
	}
	request(first, "DELETE", invites+"/"+old.Invitation.ID, adminSession.AccessToken, nil, 404, nil)
	var pendingPage staff.InvitationPage
	request(second, "GET", invites, adminSession.AccessToken, nil, 200, &pendingPage)
	if !slices.ContainsFunc(pendingPage.Invitations, func(item staff.Invitation) bool { return item.ID == pending.Invitation.ID }) ||
		slices.ContainsFunc(pendingPage.Invitations, func(item staff.Invitation) bool { return item.ID == old.Invitation.ID }) {
		t.Fatalf("unexpected pending page: %+v", pendingPage)
	}
	password := rand.Text()
	accept := func(code string) map[string]string { return map[string]string{"code": code, "password": password} }
	request(first, "POST", redeem, "", accept(old.Code), 400, nil)
	request(withoutKey, "POST", redeem, "", accept(pending.Code), 503, nil)
	template.Description = "Changed after issuance"
	request(first, "PUT", templates+"/"+template.Key, adminSession.AccessToken, template, 200, &template)
	request(second, "POST", redeem, "", accept(pending.Code), 400, nil)
	request(second, "POST", invites, adminSession.AccessToken, input, 201, &pending)
	var stored []byte
	if err := store.db.QueryRowContext(ctx, "SELECT token_hash FROM operator_invitations WHERE id = $1", pending.Invitation.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if digest, ok := tokenHash(pending.Code); !ok || !bytes.Equal(stored, digest[:]) {
		t.Fatal("invitation persisted a value other than its token digest")
	}

	constraint := "invitation_redeem_fixture_" + strings.ToLower(rand.Text())
	if _, err := store.db.ExecContext(ctx, fmt.Sprintf(`ALTER TABLE audit_log ADD CONSTRAINT %s
        CHECK (action <> 'redeem_operator_invitation' OR target <> '%s')`, constraint, pending.Invitation.ID)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		work, stop := context.WithTimeout(context.Background(), time.Second)
		defer stop()
		if _, err := peer.db.ExecContext(work, "ALTER TABLE audit_log DROP CONSTRAINT IF EXISTS "+constraint); err != nil {
			t.Error(err)
		}
	})
	request(first, "POST", redeem, "", accept(pending.Code), 500, nil)
	var created bool
	if err := peer.db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM accounts WHERE username = $1)`, pending.Invitation.Username).
		Scan(&created); err != nil || created {
		t.Fatalf("failed invitation audit left an account visible on the other host: %v, %v", created, err)
	}
	if _, err := peer.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}

	raw, err := json.Marshal(accept(pending.Code))
	if err != nil {
		t.Fatal(err)
	}
	statuses := make(chan int, 2)
	for _, host := range []*httptest.Server{first, second} {
		go func() {
			response, err := host.Client().Post(host.URL+redeem, "application/json", bytes.NewReader(raw))
			if err != nil {
				statuses <- 0
				return
			}
			defer response.Body.Close()
			statuses <- response.StatusCode
		}()
	}
	statusA, statusB := <-statuses, <-statuses
	if min(statusA, statusB) != 204 || max(statusA, statusB) != 400 {
		t.Fatalf("concurrent redemption statuses = %d, %d", statusA, statusB)
	}
	request(first, "POST", invites, adminSession.AccessToken, input, 409, nil)
	credentials := map[string]string{"identifier": input.Username, "password": password}
	request(first, "POST", login, "", credentials, 403, nil)
	var game Session
	request(second, "POST", "/v1/sessions", "", map[string]string{"username": input.Username, "password": password}, 201, &game)
	var details staff.Member
	request(first, "GET", staffPath+"/"+game.ID, adminSession.AccessToken, nil, 200, &details)
	if !details.MFARequired || details.MFAEnabled || details.ACLTemplate != template.Key || details.Role != Moderator ||
		details.Username != strings.ToLower(input.Username) {
		t.Fatalf("role, template and MFA must derive from issuance: %+v", details)
	}
	var setup operatorEnrollment
	request(second, "POST", enrollment, "", credentials, 200, &setup)
	seed, err := base32.StdEncoding.WithPadding(base32.NoPadding).DecodeString(setup.Secret)
	if err != nil {
		t.Fatal(err)
	}
	var now time.Time
	if err := store.db.QueryRowContext(ctx, "SELECT statement_timestamp()").Scan(&now); err != nil {
		t.Fatal(err)
	}
	var ready operatorEnrollmentResult
	request(first, "POST", enrollment+"/confirm", "", map[string]string{"challenge": setup.Challenge,
		"code": operatorCode(seed, now.Unix()/30)}, 200, &ready)
	request(second, "GET", "/v1/admin/chat", ready.Session.AccessToken, nil, 200, nil)
	request(second, "GET", staffPath, ready.Session.AccessToken, nil, 403, nil)
	request(first, "DELETE", staffPath+"/"+adminSession.ID, adminSession.AccessToken, nil, 403, nil)
	request(first, "DELETE", staffPath+"/"+game.ID, adminSession.AccessToken, nil, 204, nil)
	request(first, "DELETE", staffPath+"/"+game.ID, adminSession.AccessToken, nil, 204, nil)
	request(second, "GET", "/v1/admin/chat", ready.Session.AccessToken, nil, 401, nil)
	request(second, "GET", staffPath+"/"+game.ID, adminSession.AccessToken, nil, 404, nil)
	if identity, err := peer.Authenticate(ctx, game.AccessToken); err != nil || identity.Role != Player {
		t.Fatalf("staff revocation must preserve game identity as player: %+v %v", identity, err)
	}
	request(second, "DELETE", templates+"/"+template.Key+"?revision="+template.Revision, adminSession.AccessToken, nil, 204, nil)

	input.Username, input.Email, input.Template, input.MFARequired = rand.Text(), address(), "", false
	request(first, "POST", invites, adminSession.AccessToken, input, 201, &pending)
	if _, err := store.db.ExecContext(ctx, "UPDATE operator_invitations SET expires_at = statement_timestamp() WHERE id = $1", pending.Invitation.ID); err != nil {
		t.Fatal(err)
	}
	request(second, "POST", redeem, "", accept(pending.Code), 400, nil)
	if err := staff.PruneExpiredInvitations(ctx, store.db); err != nil {
		t.Fatal(err)
	}
	request(first, "DELETE", invites+"/"+pending.Invitation.ID, adminSession.AccessToken, nil, 404, nil)
	request(first, "POST", invites, adminSession.AccessToken, input, 201, &pending)
	request(second, "DELETE", invites+"/"+pending.Invitation.ID, adminSession.AccessToken, nil, 204, nil)
	request(first, "POST", redeem, "", accept(pending.Code), 400, nil)
	request(first, "POST", invites, adminSession.AccessToken, input, 201, &pending)
	if _, err := peer.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), Email: input.Email, DisplayName: "Existing player", Password: rand.Text()}, Player); err != nil {
		t.Fatal(err)
	}
	request(second, "POST", redeem, "", accept(pending.Code), 409, nil)
	request(second, "DELETE", invites+"/"+pending.Invitation.ID, adminSession.AccessToken, nil, 204, nil)
}
