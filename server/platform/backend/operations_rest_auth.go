package backend

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a *API) refreshSessionREST(ctx context.Context, token string) (Session, error) {
	if len(a.operations["sessions.refresh"].hooks) == 0 {
		return a.store.Refresh(ctx, token)
	}
	user, err := identity.RefreshSubject(ctx, a.store.db, token)
	if err != nil {
		return Session{}, err
	}
	// The public refresh path also serves the admin console. Gameplay hooks
	// never control or observe operator credential rotation.
	if user.Scope != "game" {
		return a.store.Refresh(ctx, token)
	}
	return runSessionREST(a, ctx, "sessions.refresh", gameOperationCaller(user), EmptyOperationInput{},
		func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
			// Reverify and claim the original credential under the normal lock.
			return a.store.Refresh(ctx, token)
		})
}
