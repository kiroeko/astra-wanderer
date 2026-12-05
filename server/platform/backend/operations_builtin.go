package backend

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

// EmptyOperationInput is used for operations with no caller-provided fields.
type EmptyOperationInput = httpapi.EmptyInput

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
	var operations []Operation
	if !a.disableAccountSaveSlots {
		operations = append(operations, a.saveSlotsOperation())
	}
	if !a.disableCharacterCreation {
		operations = append(operations, a.createCharacterOperation())
	}
	return operations
}

func (a *API) saveSlotsOperation() Operation {
	listSaveSlots := NewOperation(OperationDefinition{
		ID: "save_slots.list", Summary: "列出账号的存档槽和版本",
		InputSchema: json.RawMessage(EmptyOperationSchema), OperatorPermission: "storage.read", TargetAccount: true,
	}, func(ctx context.Context, caller OperationCaller, _ EmptyOperationInput) (SaveSlotList, error) {
		slots, err := a.store.ListSaveSlots(ctx, caller.SubjectAccountID)
		return SaveSlotList{Slots: slots}, err
	})
	listSaveSlots.method, listSaveSlots.path = http.MethodGet, "/v1/save-slots"
	return listSaveSlots
}

func (a *API) createCharacterOperation() Operation {
	templateKeys := slices.Sorted(maps.Keys(a.templates))
	example := templateKeys[0]
	for _, key := range templateKeys {
		if !a.templates[key].RequiresAcquisition {
			example = key
			break
		}
	}
	characterExample, _ := json.Marshal(CharacterCreateInput{Name: "玩家角色", Template: example})
	createCharacter := NewOperation(OperationDefinition{
		ID: "characters.create", Summary: "按已登记的模板创建角色",
		InputSchema:  json.RawMessage(`{"type":"object","properties":{"name":{"type":"string"},"template":{"type":"string","pattern":"^[A-Za-z0-9_.-]{1,64}$"}},"required":["name","template"],"additionalProperties":false}`),
		InputExample: characterExample,
	}, func(ctx context.Context, caller OperationCaller, input CharacterCreateInput) (Character, error) {
		template, found := a.templates[input.Template]
		if !found {
			return Character{}, ErrInvalid
		}
		if template.RequiresAcquisition {
			return Character{}, ErrForbidden
		}
		return a.store.CreateCharacter(ctx, caller.SubjectAccountID, input.Name, template.Key, template.Initial)
	})
	createCharacter.method, createCharacter.path, createCharacter.status = http.MethodPost, "/v1/characters", http.StatusCreated
	return createCharacter
}
