package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

type operationFixtureInput struct {
	Amount int64 `json:"amount"`
}

type operationFixtureOutput struct {
	Account string   `json:"account"`
	Amount  int64    `json:"amount"`
	Marks   []string `json:"marks"`
}

const fixtureOperationSchema = `{"type":"object","properties":{"amount":{"type":"integer","minimum":1,"maximum":9007199254740994}},"required":["amount"],"additionalProperties":false}`

func fixtureOperation(id string, handler func(context.Context, OperationCaller, operationFixtureInput) (operationFixtureOutput, error)) Operation {
	return NewOperation(OperationDefinition{ID: id, Summary: "Player fixture", InputSchema: json.RawMessage(fixtureOperationSchema),
		InputExample: json.RawMessage(`{"amount":1}`)}, handler)
}

func TestOperationRegistrationValidation(t *testing.T) {
	handler := func(context.Context, OperationCaller, operationFixtureInput) (operationFixtureOutput, error) {
		return operationFixtureOutput{}, nil
	}
	valid := fixtureOperation("farm.stats", handler)
	if _, err := makeOperationRegistry([]Operation{valid}, []OperationHook{
		NewOperationHook[operationFixtureInput, operationFixtureOutput]("farm.stats", func(context.Context, OperationCaller, *operationFixtureInput) error { return nil }, nil),
	}); err != nil {
		t.Fatal(err)
	}
	wrongType := NewOperationHook[EmptyOperationInput, operationFixtureOutput]("farm.stats", func(context.Context, OperationCaller, *EmptyOperationInput) error { return nil }, nil)
	missingOperation := wrongType
	missingOperation.id = "another.stats"
	badSchema := valid
	badSchema.definition.InputSchema = json.RawMessage(`{"type":"object","additionalProperties":false,"$ref":"https://example.invalid/ref"}`)
	badExample := valid
	badExample.definition.InputExample = json.RawMessage(`{"amount":0}`)
	badPermission := valid
	badPermission.definition.OperatorPermission = "unregistered.read"
	for _, test := range []struct {
		name  string
		ops   []Operation
		hooks []OperationHook
	}{
		{"duplicate", []Operation{valid, valid}, nil}, {"invalid key", []Operation{fixtureOperation("Farm/stats", handler)}, nil},
		{"mismatched hook", []Operation{valid}, []OperationHook{wrongType}}, {"unknown hook", []Operation{valid}, []OperationHook{missingOperation}},
		{"remote schema", []Operation{badSchema}, nil}, {"invalid example", []Operation{badExample}, nil},
		{"invalid permission", []Operation{badPermission}, nil}, {"missing handler", []Operation{fixtureOperation("farm.stats", nil)}, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, err := makeOperationRegistry(test.ops, test.hooks); err == nil {
				t.Fatal("invalid operation registration was accepted")
			}
		})
	}
}

func TestPostgresRuntimeOperationsAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	player := roomTestSession(t, ctx, first, Player, "game")
	other := roomTestSession(t, ctx, first, Player, "game")
	admin := roomTestSession(t, ctx, first, Admin, "operator")
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	moderator := roomTestSession(t, ctx, first, Moderator, "operator")
	var writes, rewrites atomic.Int64
	type observation struct {
		caller OperationCaller
		name   string
		err    error
	}
	committed := make(chan observation, 2)
	observedCaller := make(chan OperationCaller, 8)
	configure := func(options *APIOptions) {
		custom := fixtureOperation("farm.stats", func(_ context.Context, caller OperationCaller, input operationFixtureInput) (operationFixtureOutput, error) {
			observedCaller <- caller
			return operationFixtureOutput{Account: caller.SubjectAccountID, Amount: input.Amount, Marks: []string{"handler"}}, nil
		})
		custom.definition.OperatorPermission = "configs.read"
		custom.definition.TargetAccount = true
		slow := fixtureOperation("expedition.stats", func(ctx context.Context, _ OperationCaller, _ operationFixtureInput) (operationFixtureOutput, error) {
			<-ctx.Done()
			return operationFixtureOutput{}, ctx.Err()
		})
		slow.definition.Timeout = 30 * time.Millisecond
		options.Operations = []Operation{custom, slow}
		options.OperationHooks = []OperationHook{
			NewOperationHook[operationFixtureInput, operationFixtureOutput]("farm.stats", func(_ context.Context, _ OperationCaller, input *operationFixtureInput) error {
				rewrites.Add(1)
				if input.Amount == 4 {
					input.Amount = 0
				}
				return nil
			}, func(_ context.Context, _ OperationCaller, _ operationFixtureInput, output operationFixtureOutput) error {
				output.Marks[0] = "observer mutation"
				panic("private observer failure")
			}),
			NewOperationHook[CharacterCreateInput, Character]("characters.create", func(_ context.Context, _ OperationCaller, input *CharacterCreateInput) error {
				if input.Name == "blocked" {
					return ErrForbidden
				}
				input.Name = "Rule " + input.Name
				return nil
			}, func(ctx context.Context, caller OperationCaller, input CharacterCreateInput, value Character) error {
				writes.Add(1)
				live, err := first.Character(ctx, caller.SubjectAccountID, value.ID)
				if err == nil && live.Name != input.Name {
					err = errors.New("after hook observed an incorrect committed name")
				}
				committed <- observation{caller, live.Name, err}
				return err
			}),
		}
	}
	left, right := guestTestHost(t, first, configure), guestTestHost(t, second, configure)
	request := func(host *httptest.Server, method, path string, session Session, input string, status int, output any) {
		t.Helper()
		roomTestRequest(t, ctx, host, method, path, session.AccessToken, input, status, output)
	}
	const rpc = "/v1/rpc/farm.stats"
	const catalog = "/v1/admin/operations"
	const invoke = catalog + "/farm.stats/invoke"
	const validInput = `{"amount":9007199254740993.0}`
	for _, malformed := range []string{"null", "{}", `{"amount":"1"}`, `{"amount":1,"actor_id":"bogus"}`, `{"amount":1} {}`, `{"amount":9007199254740995}`, strings.Repeat(" ", maxJSONBodyBytes) + validInput} {
		request(left, http.MethodPost, rpc, player, malformed, 400, nil)
	}
	request(left, http.MethodPost, rpc, Session{}, validInput, 401, nil)
	request(left, http.MethodPost, rpc, operator, validInput, 403, nil)
	request(left, http.MethodPost, "/v1/rpc/characters.create", player, validInput, 404, nil)
	request(left, http.MethodPost, "/v1/rpc/unknown", player, validInput, 404, nil)
	if rewrites.Load() != 0 {
		t.Fatal("hook observed invalid or unauthorized input")
	}
	request(left, http.MethodPost, rpc, player, `{"amount":4}`, 400, nil)
	var reply operationFixtureOutput
	request(right, http.MethodPost, rpc, player, validInput, 200, &reply)
	if reply.Account != player.ID || reply.Amount != 9007199254740993 || !slices.Equal(reply.Marks, []string{"handler"}) {
		t.Fatalf("incorrect RPC result: %+v", reply)
	}
	if caller := <-observedCaller; caller.ActorAccountID != player.ID || caller.SubjectAccountID != player.ID || caller.SessionID != player.SessionID || caller.Operator {
		t.Fatalf("incorrect player identity: %+v", caller)
	}
	request(right, http.MethodPost, "/v1/rpc/expedition.stats", player, `{"amount":1}`, 503, nil)
	request(left, http.MethodPost, "/v1/characters", player, `{"name":"blocked","template":"guest-fixture"}`, 403, nil)
	request(left, http.MethodPost, "/v1/characters", player, `{"name":"wrong","template":"missing"}`, 400, nil)
	var character Character
	request(right, http.MethodPost, "/v1/characters", player, `{"name":"Remote","template":"guest-fixture"}`, 201, &character)
	if result := <-committed; result.err != nil || character.Name != "Rule Remote" || character.Name != result.name ||
		result.caller.SubjectAccountID != player.ID || writes.Load() != 1 {
		t.Fatalf("transaction hook did not observe exactly one committed write: %+v %+v", character, result)
	}
	request(left, http.MethodGet, catalog, player, "", 403, nil)
	request(left, http.MethodGet, catalog, moderator, "", 403, nil)
	var listing struct{ Operations []operationDescription }
	request(right, http.MethodGet, catalog, operator, "", 200, &listing)
	if len(listing.Operations) != 4 || listing.Operations[0].ID != "characters.create" || listing.Operations[0].Callable ||
		listing.Operations[2].ID != "farm.stats" || !listing.Operations[2].Callable || string(listing.Operations[2].InputSchema) != fixtureOperationSchema {
		t.Fatalf("catalog filter or description mismatch: %+v", listing)
	}
	var openAPI struct {
		Version string `json:"openapi"`
		Paths   map[string]map[string]struct {
			ID          string `json:"operationId"`
			Permission  string `json:"x-astra-operator-permission"`
			Callable    bool   `json:"x-astra-operator-callable"`
			RequestBody struct {
				Content map[string]struct{ Schema json.RawMessage }
			} `json:"requestBody"`
		}
	}
	request(left, http.MethodGet, catalog+"/openapi.json", operator, "", 200, &openAPI)
	doc := openAPI.Paths[rpc]["post"]
	if openAPI.Version != "3.1.0" || doc.ID != "farm.stats" || doc.Permission != "configs.read" || !doc.Callable ||
		string(doc.RequestBody.Content["application/json"].Schema) != fixtureOperationSchema {
		t.Fatalf("OpenAPI did not document the live permission and schema: %+v", doc)
	}
	request(left, http.MethodGet, "/api/reference", Session{}, "", 404, nil)
	request(right, http.MethodPut, "/v1/save-slots/3", other, `{"value":{"private":true}}`, 200, nil)
	var saves SaveSlotList
	request(left, http.MethodPost, catalog+"/save_slots.list/invoke", operator,
		fmt.Sprintf(`{"target_account_id":%q,"reason":"confirm slot","input":{}}`, other.ID), 200, &saves)
	if len(saves.Slots) != 1 || saves.Slots[0].Slot != 3 {
		t.Fatalf("operator did not see requested target's slot metadata: %+v", saves)
	}
	call := fmt.Sprintf(`{"target_account_id":%q,"reason":"verify scoped preview","input":%s}`, other.ID, validInput)
	request(left, http.MethodPost, invoke, operator, call, 200, &reply)
	if caller := <-observedCaller; caller.ActorAccountID != operator.ID || caller.SubjectAccountID != other.ID || caller.SessionID != operator.SessionID || !caller.Operator {
		t.Fatalf("incorrect operator and subject identity: %+v", caller)
	}
	request(left, http.MethodPost, invoke, player, call, 403, nil)
	request(left, http.MethodPost, invoke, operator, `{"input":{},"reason":"invalid input","path":"/v1/admin/dashboard"}`, 400, nil)
	request(left, http.MethodPost, catalog+"/characters.create/invoke", admin, call, 403, nil)
	request(left, http.MethodPost, invoke, operator, strings.Replace(call, other.ID, rand.Text(), 1), 404, nil)
	audit, err := second.auditHistory(ctx, auditFilter{Actor: operator.ID, Action: operatorOperationAction, Target: "farm.stats", Limit: 10})
	if err != nil || len(audit) != 2 || audit[0].Outcome != "failed" || audit[1].Outcome != "success" ||
		strings.Contains(string(audit[1].Details), "amount") || !strings.Contains(string(audit[1].Details), other.ID) {
		t.Fatalf("missing or unsafe operation audit: %+v %v", audit, err)
	}
	key := "operation-fixture-" + strings.ToLower(rand.Text())
	_, err = first.saveOperatorTemplate(ctx, admin.Identity, staff.Template{Key: key, Name: "Operations without config", Permissions: []string{
		operationsReadPermission, operationsInvokePermission, "accounts.read", "storage.read",
	}}, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.assignOperatorTemplate(ctx, admin.Identity, operator.ID, "", key); err != nil {
		t.Fatal(err)
	}
	request(right, http.MethodGet, catalog, operator, "", 200, &listing)
	if len(listing.Operations) != 3 || slices.ContainsFunc(listing.Operations, func(item operationDescription) bool { return item.ID == "farm.stats" }) {
		t.Fatalf("peer advertised inaccessible operation after ACL change: %+v", listing)
	}
	request(right, http.MethodPost, invoke, operator, call, 404, nil)
	if err := first.Logout(ctx, operator.Identity); err != nil {
		t.Fatal(err)
	}
	request(right, http.MethodGet, catalog, operator, "", 401, nil)
}
