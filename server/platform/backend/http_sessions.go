package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a *API) registerPasswordSessions(deviceTakeover, allowRegistration bool) error {
	public := func(pattern string, handle httpapi.Endpoint) {
		a.handle(pattern, a.rateAuth(handle))
	}
	use := sessions.PasswordUseCases{
		Login: func(ctx context.Context, username, password string) (Session, error) {
			return runSessionREST(a, ctx, "sessions.login", OperationCaller{}, EmptyOperationInput{},
				func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
					return a.store.Login(ctx, username, password)
				})
		},
		Refresh: a.refreshSessionREST,
		Logout: func(ctx context.Context, user Identity) error {
			return runGameOperationEmpty(a, ctx, user, "sessions.logout", EmptyOperationInput{},
				func(ctx context.Context, _ EmptyOperationInput) error { return a.store.Logout(ctx, user) })
		},
	}
	if allowRegistration {
		use.Create = func(ctx context.Context, input identity.PasswordRegistration) (Account, error) {
			return runAccountREST(a, ctx, "accounts.create", OperationCaller{}, DisplayNameHookInput{input.DisplayName},
				func(ctx context.Context, projected DisplayNameHookInput) (Account, error) {
					input.DisplayName = projected.DisplayName
					if a.initializePlayer != nil {
						return playeraccounts.Register(ctx, a.store.db, a.store.passwords, input, a.initializePlayer)
					}
					return a.store.CreateAccount(ctx, input, Player)
				})
		}
	}
	if deviceTakeover {
		use.DeviceLogin = a.loginGameDevice
		a.Protect("GET /v1/rooms/{room}/session-handoff/{character}", a.gameRoomHandoff)
	}
	return sessions.RegisterPassword(public, a.Protect, use, a.requireClientRelease)
}
