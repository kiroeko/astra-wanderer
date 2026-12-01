package backend

import (
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/application/playeraccounts"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func (a *API) listOperatorStarterTemplates(w http.ResponseWriter, _ *http.Request, _ Identity) error {
	templates := make([]CharacterTemplate, 0, len(a.templates))
	for _, key := range slices.Sorted(maps.Keys(a.templates)) {
		template := a.templates[key]
		if !template.RequiresAcquisition {
			templates = append(templates, template)
		}
	}
	return Respond(w, templates, nil)
}

func (a *API) provisionOperatorPlayer(w http.ResponseWriter, r *http.Request, actor Identity) error {
	var input struct {
		identity.PasswordRegistration
		StarterTemplate string `json:"starter_template"`
		Reason          string `json:"reason"`
	}
	if err := ReadJSON(w, r, &input); err != nil {
		return err
	}
	starter, ok := a.templates[input.StarterTemplate]
	if !ok {
		return ErrInvalid
	}
	access, err := requestBearerHash(r)
	if err != nil {
		return err
	}
	result, err := playeraccounts.Provision(r.Context(), a.store.db, a.store.passwords, actor, access,
		r.Header.Get("Idempotency-Key"), input.Reason, input.PasswordRegistration, starter)
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusCreated, result)
	return nil
}
