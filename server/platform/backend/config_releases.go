package backend

import (
	"net/http"
	"strconv"

	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/configs"
)

func (a *API) registerConfigRoutes() {
	a.registerRuntimeSettings()
	a.Protect("GET /v1/configs", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		limit := configs.MaxPageSize
		if value := r.URL.Query().Get("limit"); value != "" {
			var err error
			limit, err = strconv.Atoi(value)
			if err != nil {
				return ErrInvalid
			}
		}
		page, err := a.store.Configs.List(r.Context(), user.ID, r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.Protect("GET /v1/configs/{key}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		release, err := a.store.Configs.Read(r.Context(), user.ID, r.PathValue("key"))
		return Respond(w, release, err)
	})
	a.operator("GET /v1/admin/configs", "configs.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		releases, err := a.store.Configs.History(r.Context())
		return Respond(w, releases, err)
	})
	a.operator("GET /v1/admin/config-definitions", "configs.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		definitions, err := a.store.Configs.Definitions(r.Context())
		return Respond(w, definitions, err)
	})
	a.operator("POST /v1/admin/configs", "configs.write", func(w http.ResponseWriter, r *http.Request, operator Identity) error {
		var input configs.Publication
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		release, err := a.store.publishConfig(r.Context(), operator, r.Header.Get("Idempotency-Key"), input)
		return Respond(w, release, err)
	})
	a.operator("DELETE /v1/admin/configs/{key}", "configs.write", func(w http.ResponseWriter, r *http.Request, operator Identity) error {
		release, err := a.store.resetConfig(r.Context(), operator, r.Header.Get("Idempotency-Key"), r.PathValue("key"))
		return Respond(w, release, err)
	})
}
