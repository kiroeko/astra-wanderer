package backend

import (
	"net/http"
	"strconv"
	"strings"
)

func (a *API) operationsOpenAPI(w http.ResponseWriter, r *http.Request, actor Identity) error {
	operations, err := a.operationDescriptions(r, actor)
	if err != nil {
		return err
	}
	paths := make(map[string]map[string]any)
	for _, item := range operations {
		method := strings.ToLower(item.Method)
		responses := map[string]any{
			strconv.Itoa(item.status): map[string]any{
				"description": "Operation result", "content": map[string]any{"application/json": map[string]any{}},
			},
			"default": map[string]any{"description": "Backend error code and message"},
		}
		description := map[string]any{
			"operationId": item.ID, "summary": item.Summary, "responses": responses,
			"security":      []map[string][]string{{"gameBearer": {}}},
			"x-astra-scope": item.Scope, "x-astra-operator-callable": item.Callable,
		}
		if item.OperatorPermission != "" {
			description["x-astra-operator-permission"] = item.OperatorPermission
			description["x-astra-operator-target-account"] = item.TargetAccount
		}
		if item.Method != http.MethodGet {
			description["requestBody"] = map[string]any{
				"required": true, "content": map[string]any{"application/json": map[string]any{
					"schema": item.InputSchema, "example": item.InputExample,
				}},
			}
		}
		if paths[item.Path] == nil {
			paths[item.Path] = make(map[string]any)
		}
		paths[item.Path][method] = description
	}
	return Respond(w, map[string]any{
		"openapi": "3.1.0", "info": map[string]string{"title": "Astra registered operations", "version": "1"}, "paths": paths,
		"components": map[string]any{"securitySchemes": map[string]any{
			"gameBearer": map[string]string{"type": "http", "scheme": "bearer"},
		}},
	}, nil)
}
