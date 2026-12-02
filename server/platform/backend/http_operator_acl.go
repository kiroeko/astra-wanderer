package backend

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func (a *API) operatorSession(pattern string, handler accountEndpoint) {
	a.mux.Handle(pattern, a.operatorSessionHandler(pattern, handler))
}

func (a *API) operatorSessionHandler(pattern string, handler accountEndpoint) http.Handler {
	return a.endpointHandler(pattern, 5*time.Second, func(w http.ResponseWriter, r *http.Request) error {
		user, err := a.authenticate(r, "operator")
		if err != nil {
			return err
		}
		if roleLevel(user.Role) < roleLevel(Moderator) {
			return ErrForbidden
		}
		return handler(w, r, user)
	})
}

func (a *API) operator(pattern, permission string, handler accountEndpoint) {
	a.mux.Handle(pattern, a.operatorHandler(pattern, permission, handler))
}

func (a *API) ProtectOperator(pattern, permission string, handler PlayerHandler) {
	a.operator(pattern, permission, handler)
}

func (a *API) operatorHandler(pattern, permission string, handler accountEndpoint) http.Handler {
	if !staff.KnownPermission(permission) {
		panic("unknown operator permission: " + permission)
	}
	return a.operatorSessionHandler(pattern, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.authorizeOperator(r.Context(), user, permission); err != nil {
			return err
		}
		return handler(w, r, user)
	})
}

func (a *API) authorizeOperator(ctx context.Context, user Identity, permission string) error {
	return staff.Authorize(ctx, a.store.db, user, permission)
}

func (a *API) registerOperatorACL() {
	a.operatorSession("GET /v1/admin/access", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		rights, err := operatorStorageAccess(r.Context(), a.store.db, user)
		access := rights.access
		if err == nil && len(rights.scopes) == 0 {
			access.Permissions = slices.DeleteFunc(access.Permissions, func(key string) bool { return key == scopedStoragePermission })
		}
		return Respond(w, access, err)
	})
	a.operatorSession("GET /v1/admin/modes", func(w http.ResponseWriter, _ *http.Request, _ Identity) error {
		return Respond(w, a.rooms.Modes(), nil)
	})
	const templates = "/v1/admin/acl/templates"
	a.operator("GET "+templates, "acl.manage", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		limit := 100
		if raw := r.URL.Query().Get("limit"); raw != "" {
			parsed, err := strconv.Atoi(raw)
			if err != nil {
				return ErrInvalid
			}
			limit = parsed
		}
		page, err := staff.ListTemplates(r.Context(), a.store.db, r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("POST "+templates, "acl.manage", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input staff.Template
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		item, err := a.store.saveOperatorTemplate(r.Context(), user, input, true)
		if err != nil {
			return err
		}
		writeJSON(w, http.StatusCreated, item)
		return nil
	})
	a.operator("PUT "+templates+"/{key}", "acl.manage", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input staff.Template
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		key := r.PathValue("key")
		if input.Key != "" && input.Key != key {
			return ErrInvalid
		}
		input.Key = key
		item, err := a.store.saveOperatorTemplate(r.Context(), user, input, false)
		return Respond(w, item, err)
	})
	a.operator("DELETE "+templates+"/{key}", "acl.manage", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		return emptyResponse(w, a.store.deleteOperatorTemplate(r.Context(), user, r.PathValue("key"), r.URL.Query().Get("revision")))
	})
	a.operator("PATCH /v1/admin/accounts/{account}/access", "acl.manage", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input struct {
			Previous *string `json:"previous"`
			Template *string `json:"template"`
		}
		if err := ReadJSON(w, r, &input); err != nil {
			return err
		}
		if input.Previous == nil || input.Template == nil {
			return ErrInvalid
		}
		return emptyResponse(w, a.store.assignOperatorTemplate(r.Context(), user, r.PathValue("account"), *input.Previous, *input.Template))
	})
}
