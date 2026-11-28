package backend

import (
	"context"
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
	if _, valid := operatorRules[permission]; !valid {
		panic("unknown operator permission: " + permission)
	}
	a.operatorSession(pattern, func(w http.ResponseWriter, r *http.Request, user Identity) error {
		if err := a.authorizeOperator(r.Context(), user, permission); err != nil {
			return err
		}
		return handler(w, r, user)
	})
}

func (a *API) authorizeOperator(ctx context.Context, user Identity, permission string) error {
	minimum, valid := operatorRules[permission]
	if !valid || user.Scope != "operator" || roleLevel(user.Role) < roleLevel(minimum) {
		return ErrForbidden
	}
	if user.Role == Admin {
		return nil
	}
	access, err := a.store.readOperatorAccess(ctx, user)
	if err != nil {
		return err
	}
	if !slices.Contains(access.Permissions, permission) {
		return ErrForbidden
	}
	return nil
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
