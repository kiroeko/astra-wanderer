package backend

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
)

// EmptyOperationInput is used for operations with no caller-provided fields.
type EmptyOperationInput struct{}

// EmptyOperationSchema accepts one JSON object with no fields.
const EmptyOperationSchema = `{"type":"object","additionalProperties":false}`

// CharacterCreateInput is the body of POST /v1/characters.
type CharacterCreateInput struct {
	Name     string `json:"name"`
	Template string `json:"template"`
}

type SaveSlotList struct {
	Slots []SaveSlotMetadata `json:"slots"`
}

func (a *API) builtinOperations() []Operation {
	listSaveSlots := NewOperation(OperationDefinition{
		ID: "save_slots.list", Summary: "列出账号的存档槽和版本",
		InputSchema: json.RawMessage(EmptyOperationSchema), OperatorPermission: "storage.read", TargetAccount: true,
	}, func(ctx context.Context, caller OperationCaller, _ EmptyOperationInput) (SaveSlotList, error) {
		slots, err := a.store.ListSaveSlots(ctx, caller.SubjectAccountID)
		return SaveSlotList{Slots: slots}, err
	})
	listSaveSlots.method, listSaveSlots.path = http.MethodGet, "/v1/save-slots"
	characterExample, _ := json.Marshal(CharacterCreateInput{Name: "玩家角色", Template: slices.Sorted(maps.Keys(a.templates))[0]})
	createCharacter := NewOperation(OperationDefinition{
		ID: "characters.create", Summary: "按已登记的模板创建角色",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"template":{"type":"string","pattern":"^[A-Za-z0-9_.-]{1,64}$"}},"required":["name","template"],"additionalProperties":false}`),
		InputExample: characterExample,
	}, func(ctx context.Context, caller OperationCaller, input CharacterCreateInput) (Character, error) {
		template, found := a.templates[input.Template]
		if !found {
			return Character{}, ErrInvalid
		}
		return a.store.CreateCharacter(ctx, caller.SubjectAccountID, input.Name, template.Key, template.Initial)
	})
	createCharacter.method, createCharacter.path, createCharacter.status = http.MethodPost, "/v1/characters", http.StatusCreated
	return []Operation{listSaveSlots, createCharacter}
}
