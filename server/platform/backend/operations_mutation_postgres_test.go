package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type operatorMutationFixtureInput struct {
	Note   string `json:"note"`
	Number int64  `json:"number"`
}

type operatorMutationFixtureResult struct {
	NoteID uint64 `json:"note_id,string"`
	Note   string `json:"note"`
	Number int64  `json:"number"`
}

func testOperatorMutationDefinition(permission string) OperationDefinition {
	return OperationDefinition{ID: "support.annotate", Summary: "Add support note",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"note":{"type":"string","minLength":1,"maxLength":200},"number":{"type":"integer","minimum":1,"maximum":9007199254740993}},"required":["note","number"],"additionalProperties":false}`),
		InputExample: json.RawMessage(`{"note":"Example","number":9007199254740993}`), OperatorPermission: permission,
	}
}

func TestOperatorMutationRegistration(t *testing.T) {
	handler := func(context.Context, OperatorMutationTx, OperationCaller, operatorMutationFixtureInput) (operatorMutationFixtureResult, error) {
		return operatorMutationFixtureResult{}, nil
	}
	for _, permission := range []string{"notes.write", "notes.read", "unknown.write", ""} {
		operation := NewOperatorMutation(testOperatorMutationDefinition(permission), handler)
		_, err := makeOperationRegistry([]Operation{operation}, nil)
		if (err == nil) != (permission == "notes.write") {
			t.Fatalf("mutation permission %q: %v", permission, err)
		}
	}
	operation := NewOperatorMutation(testOperatorMutationDefinition("notes.write"), handler)
	hook := NewOperationHook[operatorMutationFixtureInput, operatorMutationFixtureResult](operation.definition.ID,
		func(context.Context, OperationCaller, *operatorMutationFixtureInput) error { return nil }, nil)
	if _, err := makeOperationRegistry([]Operation{operation}, []OperationHook{hook}); err == nil {
		t.Fatal("player hook accepted for a transactional operator mutation")
	}
}

func TestOperatorMutationTxOnlyExposesStatements(t *testing.T) {
	got := reflect.TypeFor[*OperatorMutationTx]()
	want := []string{"ExecContext", "QueryContext", "QueryRowContext"}
	if got.NumMethod() != len(want) {
		t.Fatalf("%s exposes %d methods, want %v", got, got.NumMethod(), want)
	}
	for index, name := range want {
		if got.Method(index).Name != name {
			t.Fatalf("%s exposes %s, want %s", got, got.Method(index).Name, name)
		}
	}
}

func TestPostgresOperatorMutationAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	player := roomTestSession(t, ctx, first, Player, "game")
	other := roomTestSession(t, ctx, first, Player, "game")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	configure := func(options *APIOptions) {
		operation := NewOperatorMutation(testOperatorMutationDefinition("notes.write"),
			func(ctx context.Context, tx OperatorMutationTx, caller OperationCaller, input operatorMutationFixtureInput) (operatorMutationFixtureResult, error) {
				result := operatorMutationFixtureResult{Note: input.Note, Number: input.Number}
				if !caller.Operator || caller.ActorAccountID != operator.ID || caller.SubjectAccountID == caller.ActorAccountID ||
					caller.SessionID != operator.SessionID || OperationTraceID(ctx) == "" {
					return result, fmt.Errorf("incorrect extension identity: %+v", caller)
				}
				err := tx.QueryRowContext(ctx, `INSERT INTO account_notes (account_id, author_id, request_id, body)
					VALUES ($1, $2, $3, $4) RETURNING id`, caller.SubjectAccountID, caller.ActorAccountID, rand.Text(), input.Note).Scan(&result.NoteID)
				if err == nil && input.Number == 13 {
					panic("private callback failure after writing")
				}
				return result, err
			})
		options.Operations = []Operation{operation}
	}
	left, right := guestTestHost(t, first, configure), guestTestHost(t, second, configure)
	const catalog = "/v1/admin/operations"
	const invoke = catalog + "/support.annotate/invoke"
	const rpc = "/v1/rpc/support.annotate"
	const note = "Private case 9007199254740993"
	input := fmt.Sprintf(`{"note":%q,"number":9007199254740993.0}`, note)
	body := func(account, reason, raw string) string {
		return fmt.Sprintf(`{"target_account_id":%q,"reason":%q,"input":%s}`, account, reason, raw)
	}
	send := func(host *httptest.Server, method, path, bearer, key, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		response := httptest.NewRecorder()
		host.Config.Handler.ServeHTTP(response, req)
		return response
	}
	expect := func(response *httptest.ResponseRecorder, status int) string {
		t.Helper()
		if response.Code != status {
			t.Fatalf("HTTP status %d want %d: %s", response.Code, status, response.Body)
		}
		return response.Body.String()
	}
	grants := []string{operationsReadPermission, operationsInvokePermission, "accounts.read", "notes.write"}
	template, err := first.saveOperatorTemplate(ctx, admin.Identity, staff.Template{Key: rand.Text(), Name: "Support tooling",
		Permissions: grants}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.assignOperatorTemplate(ctx, admin.Identity, operator.ID, "", template.Key); err != nil {
		t.Fatal(err)
	}
	changeGrants := func(permissions []string) {
		t.Helper()
		template.Permissions = permissions
		updated, err := first.saveOperatorTemplate(ctx, admin.Identity, template, false)
		if err != nil {
			t.Fatal(err)
		}
		template = updated
	}
	want := body(player.ID, "Verify support case", input)
	key := rand.Text()
	expect(send(left, http.MethodPost, rpc, player.AccessToken, key, input), http.StatusNotFound)
	expect(send(left, http.MethodPost, invoke, player.AccessToken, key, want), http.StatusForbidden)
	expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, want), http.StatusForbidden)
	description := func(callable bool) {
		t.Helper()
		var listing struct{ Operations []operationDescription }
		roomTestRequest(t, ctx, left, http.MethodGet, catalog, operator.AccessToken, "", http.StatusOK, &listing)
		for _, item := range listing.Operations {
			if item.ID == "support.annotate" {
				if item.Scope != "operator" || !item.Mutating || item.Callable != callable || item.Method != http.MethodPost || item.Path != invoke {
					t.Fatalf("unexpected write catalog: %+v", item)
				}
				return
			}
		}
		t.Fatal("operator mutation missing from catalog")
	}
	description(false)
	changeGrants(append(grants, operationsMutatePermission))
	description(true)
	openAPI := expect(send(right, http.MethodGet, catalog+"/openapi.json", operator.AccessToken, "", ""), http.StatusOK)
	if !strings.Contains(openAPI, invoke) || strings.Contains(openAPI, rpc) ||
		!strings.Contains(openAPI, `"security":[{"operatorBearer":[]}]`) || !strings.Contains(openAPI, `"name":"Idempotency-Key"`) {
		t.Fatalf("mutation OpenAPI was not console-scoped: %s", openAPI)
	}
	expect(send(left, http.MethodPost, invoke, operator.AccessToken, "", want), http.StatusBadRequest)
	expect(send(left, http.MethodPost, invoke, operator.AccessToken, key, body("", "Missing target", input)), http.StatusBadRequest)
	expect(send(left, http.MethodPost, invoke, operator.AccessToken, key, body(rand.Text(), "Unknown target", input)), http.StatusNotFound)
	expect(send(left, http.MethodPost, invoke, operator.AccessToken, key, body(player.ID, "Bad schema", `{"note":"Value","number":"1"}`)), http.StatusBadRequest)
	broken := expect(send(left, http.MethodPost, invoke, operator.AccessToken, key, body(player.ID, "Check rollback", `{"note":"Must roll back","number":13}`)),
		http.StatusInternalServerError)
	if strings.Contains(broken, "private callback failure") {
		t.Fatalf("callback error was returned: %s", broken)
	}
	constraint := "fixture_mutation_audit_" + strings.ToLower(rand.Text())
	if _, err := first.db.ExecContext(ctx, "ALTER TABLE audit_log ADD CONSTRAINT "+constraint+
		" CHECK (action <> 'mutate_operation') NOT VALID"); err != nil {
		t.Fatal(err)
	}
	failedAudit := send(left, http.MethodPost, invoke, operator.AccessToken, key, want)
	if _, err := first.db.ExecContext(ctx, "ALTER TABLE audit_log DROP CONSTRAINT "+constraint); err != nil {
		t.Fatal(err)
	}
	expect(failedAudit, http.StatusInternalServerError)
	replies := make(chan *httptest.ResponseRecorder, 2)
	begin := make(chan struct{})
	for _, host := range []*httptest.Server{left, right} {
		go func() {
			<-begin
			replies <- send(host, http.MethodPost, invoke, operator.AccessToken, key, want)
		}()
	}
	close(begin)
	receipt := expect(<-replies, http.StatusOK)
	if duplicate := expect(<-replies, http.StatusOK); receipt != duplicate || !strings.Contains(receipt, `"number":9007199254740993`) {
		t.Fatalf("exact replay failed over two hosts: %s / %s", receipt, duplicate)
	}
	equivalent := body(player.ID, "Verify support case", fmt.Sprintf(`{"number":9007199254740993,"note":%q}`, note))
	if retry := expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, equivalent), http.StatusOK); retry != receipt {
		t.Fatalf("equivalent input received a changed result: %s", retry)
	}
	expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, body(other.ID, "Verify support case", input)), http.StatusConflict)
	expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, body(player.ID, "Changed reason", input)), http.StatusConflict)
	notes, err := second.accountNotes(ctx, player.ID, 0)
	if err != nil || len(notes) != 1 || notes[0].Body != note {
		t.Fatalf("unexpected note writes: %+v (%v)", notes, err)
	}
	audit, err := second.auditHistory(ctx, auditFilter{Actor: operator.ID, Action: operatorMutationAction, Target: player.ID, Limit: 10})
	if err != nil || len(audit) != 1 || audit[0].Outcome != "success" ||
		!strings.Contains(string(audit[0].Details), "support.annotate") || strings.Contains(string(audit[0].Details), note) {
		t.Fatalf("unexpected audit records: %+v (%v)", audit, err)
	}
	changeGrants(grants)
	expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, want), http.StatusForbidden)
	changeGrants(append(grants, operationsMutatePermission))
	deletion := fmt.Sprintf(`{"confirm_account_id":%q,"reason":"Fixture cleanup"}`, player.ID)
	expect(send(left, http.MethodDelete, "/v1/admin/accounts/"+player.ID, admin.AccessToken, rand.Text(), deletion), http.StatusAccepted)
	expect(send(right, http.MethodPost, invoke, operator.AccessToken, key, want), http.StatusNotFound)
	if err := right.Config.Handler.(*API).processAccountDeletion(ctx); err != nil {
		t.Fatal(err)
	}
	var persisted string
	if err := second.db.QueryRowContext(ctx, `SELECT response_data::text FROM operator_mutation_receipts
		WHERE actor_id = $1 AND request_key = $2`, operator.ID, key).Scan(&persisted); err != nil || persisted != "{}" {
		t.Fatalf("deleted account's opaque result remains: %s (%v)", persisted, err)
	}
}
