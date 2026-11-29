package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/sessions"
)

func (a *API) registerPasswordSessions() error {
	public := func(pattern string, handle httpapi.Endpoint) {
		a.handle(pattern, a.rateAuth(handle))
	}
	return sessions.RegisterPassword(public, a.Protect, sessions.PasswordUseCases{
		Create: func(ctx context.Context, input sessions.Registration) (Account, error) {
			return runAccountREST(a, ctx, "accounts.create", OperationCaller{}, DisplayNameHookInput{input.DisplayName},
				func(ctx context.Context, projected DisplayNameHookInput) (Account, error) {
					return a.store.CreateAccount(ctx, input.Email, projected.DisplayName, input.Password, Player)
				})
		},
		Login: func(ctx context.Context, email, password string) (Session, error) {
			return runSessionREST(a, ctx, "sessions.login", OperationCaller{}, EmptyOperationInput{},
				func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
					return a.store.Login(ctx, email, password)
				})
		},
		Refresh: a.refreshSessionREST,
		Logout: func(ctx context.Context, user Identity) error {
			return runGameOperationEmpty(a, ctx, user, "sessions.logout", EmptyOperationInput{},
				func(ctx context.Context, _ EmptyOperationInput) error { return a.store.Logout(ctx, user) })
		},
	}, a.requireClientRelease)
}
