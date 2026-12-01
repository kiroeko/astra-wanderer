package backend

import (
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a *API) provisionOperatorPlayer(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		identity.PasswordRegistration
		Reason string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	result, err := playeraccounts.Provision(r.Context(), a.store.db, a.store.passwords, actor, access,
		r.Header.Get("Idempotency-Key"), input.Reason, input.PasswordRegistration, a.initializePlayer)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, result)
	return nil
}
