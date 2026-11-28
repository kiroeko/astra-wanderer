package backend

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
)

const (
	operationsReadPermission   = "operations.read"
	operationsInvokePermission = "operations.invoke"
	operationsMutatePermission = "operations.mutate"
	operatorOperationAction    = "invoke_operation"
	operatorOperationsPath     = "/v1/admin/operations"
)

type operationDescription struct {
	ID                 string          `json:"id"`
	Summary            string          `json:"summary"`
	Method             string          `json:"method"`
	Path               string          `json:"path"`
	Scope              string          `json:"scope"`
	OperatorPermission string          `json:"operator_permission,omitempty"`
	TargetAccount      bool            `json:"target_account"`
	Callable           bool            `json:"callable"`
	Mutating           bool            `json:"mutating"`
	InputSchema        json.RawMessage `json:"input_schema"`
	InputExample       json.RawMessage `json:"input_example"`
	status             int
}

func (a *API) registerOperations(custom []Operation, hooks []OperationHook) error {
	builtin := append(a.builtinOperations(), restOperations()...)
	registry, err := makeOperationRegistry(append(builtin, custom...), hooks)
	if err != nil {
		return err
	}
	a.operations = registry
	for _, operation := range registry {
		if operation.method != "" {
			a.Protect(operation.method+" "+operation.path, func(w http.ResponseWriter, r *http.Request, user Identity) error {
				return a.serveOperation(w, r, user, operation)
			})
		}
	}
	a.Protect("POST /v1/rpc/{id}", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		operation := registry[r.PathValue("id")]
		if operation == nil || operation.method != "" || operation.rest || operation.mutate != nil {
			return ErrNotFound
		}
		return a.serveOperation(w, r, user, operation)
	})
	a.operatorSession("GET "+operatorOperationsPath, a.listOperations)
	a.operatorSession("GET "+operatorOperationsPath+"/openapi.json", a.operationsOpenAPI)
	a.operatorSession("POST "+operatorOperationsPath+"/{id}/invoke", a.invokeOperation)
	return nil
}

func (a *API) serveOperation(w http.ResponseWriter, r *http.Request, user Identity, operation *registeredOperation) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	input := []byte(`{}`)
	if operation.method != http.MethodGet {
		raw, err := io.ReadAll(limitHTTPRequestBody(w, r, maxJSONBodyBytes))
		if err != nil {
			return ErrInvalid
		}
		input = raw
	}
	output, err := a.runOperation(r.Context(), operation, OperationCaller{
		ActorAccountID: user.ID, SubjectAccountID: user.ID, SessionID: user.SessionID,
	}, input)
	if err != nil {
		return err
	}
	return writeOperationResponse(w, operation.responseStatus(), output)
}

func writeOperationResponse(w http.ResponseWriter, status int, output []byte) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(output)
	return nil
}

func (operation *registeredOperation) responseStatus() int {
	if operation.status == 0 {
		return http.StatusOK
	}
	return operation.status
}

func (operation *registeredOperation) mayDiscover(access operatorAccess) bool {
	return !operation.rest && access.allows(operationsReadPermission) && (operation.definition.OperatorPermission == "" ||
		access.allows(operation.definition.OperatorPermission))
}

func (operation *registeredOperation) mayInvoke(access operatorAccess) bool {
	return operation.mayDiscover(access) && access.allows(operationsInvokePermission) && operation.definition.OperatorPermission != "" &&
		(!operation.definition.TargetAccount || access.allows("accounts.read")) &&
		(operation.mutate == nil || access.allows(operationsMutatePermission))
}

func (access operatorAccess) allows(permission string) bool {
	return slices.Contains(access.Permissions, permission)
}

func (a *API) operationDescriptions(r *http.Request, actor Identity) ([]operationDescription, error) {
	if r.URL.RawQuery != "" {
		return nil, ErrInvalid
	}
	access, err := a.store.readOperatorAccess(r.Context(), actor)
	if err != nil {
		return nil, err
	}
	if !access.allows(operationsReadPermission) {
		return nil, ErrForbidden
	}
	result := make([]operationDescription, 0, len(a.operations))
	for _, id := range slices.Sorted(maps.Keys(a.operations)) {
		operation := a.operations[id]
		if !operation.mayDiscover(access) {
			continue
		}
		definition := operation.definition
		description := operationDescription{ID: id, Summary: definition.Summary, Method: operation.method,
			Path: operation.path, Scope: "game", OperatorPermission: definition.OperatorPermission, TargetAccount: definition.TargetAccount,
			Callable: operation.mayInvoke(access), Mutating: operation.mutate != nil, InputSchema: definition.InputSchema, InputExample: definition.InputExample,
			status: operation.responseStatus()}
		if description.Mutating {
			description.Scope, description.Method, description.Path = "operator", http.MethodPost, operatorOperationsPath+"/"+id+"/invoke"
		} else if description.Method == "" {
			description.Method, description.Path = http.MethodPost, "/v1/rpc/"+id
		}
		result = append(result, description)
	}
	return result, nil
}

func (a *API) listOperations(w http.ResponseWriter, r *http.Request, actor Identity) error {
	operations, err := a.operationDescriptions(r, actor)
	return Respond(w, struct {
		Operations []operationDescription `json:"operations"`
	}{operations}, err)
}

func (a *API) invokeOperation(w http.ResponseWriter, r *http.Request, actor Identity) error {
	if r.URL.RawQuery != "" {
		return ErrInvalid
	}
	access, err := a.store.readOperatorAccess(r.Context(), actor)
	if err != nil {
		return err
	}
	if !access.allows(operationsReadPermission) || !access.allows(operationsInvokePermission) {
		return ErrForbidden
	}
	operation := a.operations[r.PathValue("id")]
	if operation == nil || !operation.mayDiscover(access) {
		return ErrNotFound
	}
	if !operation.mayInvoke(access) {
		return ErrForbidden
	}
	var body struct {
		TargetAccount string          `json:"target_account_id"`
		Reason        string          `json:"reason"`
		Input         json.RawMessage `json:"input"`
	}
	if err := ReadJSON(w, r, &body); err != nil {
		return err
	}
	body.Reason = strings.TrimSpace(body.Reason)
	if !validOperatorReason(body.Reason) || len(body.Input) == 0 ||
		operation.definition.TargetAccount && !validOperatorID(body.TargetAccount) ||
		!operation.definition.TargetAccount && body.TargetAccount != "" {
		return ErrInvalid
	}
	if operation.mutate != nil {
		return a.invokeOperatorMutation(w, r, actor, operation, body.TargetAccount, body.Reason, body.Input)
	}
	var output []byte
	err = a.store.audit(r.Context(), actor, operatorOperationAction, operation.definition.ID, struct {
		Account string `json:"target_account_id,omitempty"`
		Reason  string `json:"reason"`
	}{body.TargetAccount, body.Reason}, func() error {
		if body.TargetAccount != "" {
			var exists bool
			err := a.store.db.QueryRowContext(r.Context(), `SELECT EXISTS(SELECT 1 FROM accounts
				WHERE id = $1 AND deletion_requested_at IS NULL AND (banned_until IS NULL OR banned_until <= statement_timestamp()))`,
				body.TargetAccount).Scan(&exists)
			if err != nil {
				return err
			}
			if !exists {
				return ErrNotFound
			}
		}
		var err error
		output, err = a.runOperation(r.Context(), operation, OperationCaller{
			ActorAccountID: actor.ID, SubjectAccountID: body.TargetAccount, SessionID: actor.SessionID, Operator: true,
		}, body.Input)
		return err
	})
	if err != nil {
		return err
	}
	return writeOperationResponse(w, http.StatusOK, output)
}
