package backend

import (
	"net/http"
	"slices"
	"strconv"
)

func (a *API) operatorSession(pattern string, handler accountEndpoint) {
	a.protectScope(pattern, "operator", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if roleLevel(user.Role) < roleLevel(Moderator) {
			return ErrForbidden
		}
		return handler(w, r, user)
	})
}

func (a *API) operator(pattern, permission string, handler accountEndpoint) {
	minimum, valid := operatorRules[permission]
	if !valid {
		panic("unknown operator permission: " + permission)
	}
	a.operatorSession(pattern, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if roleLevel(user.Role) < roleLevel(minimum) {
			return ErrForbidden
		}
		if user.Role != Admin {
			access, err := a.store.readOperatorAccess(r.Context(), user)
			if err != nil {
				return err
			}
			if !slices.Contains(access.Permissions, permission) {
				return ErrForbidden
			}
		}
		return handler(w, r, user)
	})
}

func (a *API) registerOperatorACL() {
	a.operatorSession("GET /v1/admin/access", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		access, err := a.store.readOperatorAccess(r.Context(), user)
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
		page, err := a.store.listOperatorTemplates(r.Context(), r.URL.Query().Get("after"), limit)
		return Respond(w, page, err)
	})
	a.operator("POST "+templates, "acl.manage", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		var input operatorTemplate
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
		var input operatorTemplate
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
