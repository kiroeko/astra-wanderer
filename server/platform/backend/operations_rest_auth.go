package backend

import (
	"context"
	"net/http"
)

func (a *API) refreshSessionREST(r *http.Request, token string) (Session, error) {
	if len(a.operations["sessions.refresh"].hooks) == 0 {
		return a.store.Refresh(r.Context(), token)
	}
	hash, valid := tokenHash(token)
	if !valid {
		return Session{}, ErrUnauthorized
	}
	var identity Identity
	err := a.store.db.QueryRowContext(r.Context(), `SELECT a.id, s.id, s.scope`+validRefreshSession, hash[:]).
		Scan(&identity.ID, &identity.SessionID, &identity.Scope)
	if IsMissing(err) {
		return Session{}, ErrUnauthorized
	}
	if err != nil {
		return Session{}, err
	}
	// The public refresh path also serves the admin console. Gameplay hooks
	// never control or observe operator credential rotation.
	if identity.Scope != "game" {
		return a.store.Refresh(r.Context(), token)
	}
	return runSessionREST(a, r, "sessions.refresh", gameOperationCaller(identity), EmptyOperationInput{},
		func(ctx context.Context, _ EmptyOperationInput) (Session, error) {
			// Reverify and claim the original credential under the normal lock.
			return a.store.Refresh(ctx, token)
		})
}
