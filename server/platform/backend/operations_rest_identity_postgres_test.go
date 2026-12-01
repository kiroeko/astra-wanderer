package backend

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPostgresRESTGuestAndIdentityHooksAcrossHosts(t *testing.T) {
	primary, peer := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	var rejectedRead atomic.Bool
	var beforeReads, afterReads, afterUpgrade atomic.Int64
	var lastGuest atomic.Pointer[OperationCaller]
	var lastAccount atomic.Pointer[AccountHookView]
	configure := func(options *APIOptions) {
		enableGuestFixture(options)
		options.OperationHooks = []OperationHook{
			NewOperationHook[DisplayNameHookInput, SessionHookView]("sessions.guest",
				func(_ context.Context, caller OperationCaller, input *DisplayNameHookInput) error {
					if caller != (OperationCaller{}) || input.DisplayName == "reject" {
						return ErrForbidden
					}
					if input.DisplayName != "" {
						input.DisplayName = "Verified " + input.DisplayName
					}
					return nil
				},
				func(_ context.Context, caller OperationCaller, _ DisplayNameHookInput, _ SessionHookView) error {
					lastGuest.Store(&caller)
					// An observer failure cannot make a signed credential unavailable.
					return ErrForbidden
				}),
			NewOperationHook[EmptyOperationInput, AccountHookView]("accounts.get",
				func(_ context.Context, caller OperationCaller, _ *EmptyOperationInput) error {
					beforeReads.Add(1)
					if rejectedRead.Load() || caller.ActorAccountID != caller.SubjectAccountID ||
						caller.ActorAccountID == "" || caller.SessionID == "" || caller.Operator {
						return ErrForbidden
					}
					return nil
				},
				func(_ context.Context, _ OperationCaller, _ EmptyOperationInput, result AccountHookView) error {
					afterReads.Add(1)
					lastAccount.Store(&result)
					return ErrForbidden
				}),
			NewOperationHook[EmptyOperationInput, AccountHookView]("accounts.guest_upgrade", nil,
				func(_ context.Context, _ OperationCaller, _ EmptyOperationInput, _ AccountHookView) error {
					afterUpgrade.Add(1)
					return nil
				}),
		}
	}
	a, b := guestTestHost(t, primary, configure), guestTestHost(t, peer, configure)
	key := guestTestKey()
	body := fmt.Sprintf(`{"guest_key":%q,"display_name":"reject"}`, key)
	roomTestRequest(t, ctx, a, http.MethodPost, guestFixtureLogin, "", body, 403, nil)
	roomTestRequest(t, ctx, a, http.MethodPost, guestFixtureLogin, "", `{"guest_key":"","display_name":"Start"}`, 400, nil)
	if lastGuest.Load() != nil {
		t.Fatal("failed guest attempt produced a session observation")
	}
	first := startGuestFixture(t, ctx, a, key, "Guest")
	resumed := startGuestFixture(t, ctx, b, key, "")
	observedGuest := lastGuest.Load()
	if first.ID != resumed.ID || first.SessionID == resumed.SessionID || observedGuest == nil || observedGuest.ActorAccountID != first.ID ||
		observedGuest.SessionID != resumed.SessionID || first.DisplayName != "Verified Guest" {
		t.Fatal("guest hook replaced credential identity or lost the signed session")
	}
	const path = "/v1/accounts/me"
	operator := roomTestSession(t, ctx, primary, Admin, "operator")
	roomTestRequest(t, ctx, b, http.MethodGet, path, "invalid-token", "", 401, nil)
	roomTestRequest(t, ctx, b, http.MethodGet, path, operator.AccessToken, "", 403, nil)
	if beforeReads.Load() != 0 || afterReads.Load() != 0 {
		t.Fatal("unverified or operator identity invoked the player hook")
	}
	rejectedRead.Store(true)
	roomTestRequest(t, ctx, b, http.MethodGet, path, first.AccessToken, "", 403, nil)
	if beforeReads.Load() != 1 || afterReads.Load() != 0 {
		t.Fatal("a rejected profile read reached observation")
	}
	rejectedRead.Store(false)
	var profile Identity
	roomTestRequest(t, ctx, a, http.MethodGet, path, resumed.AccessToken, "", 200, &profile)
	observed := lastAccount.Load()
	if profile.ID != first.ID || profile.SessionID != resumed.SessionID || !profile.Guest || observed == nil ||
		*observed != accountHookView(profile.Account) || afterReads.Load() != 1 {
		t.Fatalf("profile reply and observation describe different profiles: %+v %+v", profile, observed)
	}

	username, password := strings.ToLower(rand.Text()), rand.Text()
	upgrade := func(key string) string {
		return fmt.Sprintf(`{"guest_key":%q,"username":%q,"password":%q}`, key, username, password)
	}
	roomTestRequest(t, ctx, a, http.MethodPost, guestFixtureUpgrade, resumed.AccessToken, upgrade(guestTestKey()), 403, nil)
	roomTestRequest(t, ctx, a, http.MethodPost, guestFixtureUpgrade, resumed.AccessToken, upgrade(key), 200, nil)
	var converted Identity
	roomTestRequest(t, ctx, b, http.MethodGet, path, resumed.AccessToken, "", 200, &converted)
	observed = lastAccount.Load()
	if converted.ID != first.ID || converted.Username != username || converted.Email != "" || converted.Guest || observed == nil ||
		*observed != accountHookView(converted.Account) || afterUpgrade.Load() != 1 {
		t.Fatalf("guest conversion hook saw an unverified proof or changed the account: %+v", converted)
	}
}
