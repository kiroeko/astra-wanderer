package backend

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
	"slices"
	"strings"
	"testing"
)

func TestPrepareAccountImportArchive(t *testing.T) {
	api := importPlannerFixture()
	archive := accountImportArchiveFixture()
	plan, err := api.prepareAccountImport(marshalAccountImportFixture(t, archive))
	if err != nil {
		t.Fatal(err)
	}
	if plan.SourceAccount != "player-one" || plan.DisplayName != "旅人" ||
		!slices.Equal(plan.Skipped, []string{"platform_identities", "trades"}) {
		t.Fatalf("unexpected profile or archive-only sections: %+v", plan)
	}
	if len(plan.Characters) != 1 || plan.Characters[0].ID != "hero-one" ||
		!bytes.Equal(plan.Characters[0].Save, []byte(`{"format_version":1,"data":{"xp":17}}`)) {
		t.Fatalf("unexpected character restore: %+v", plan.Characters)
	}
	if len(plan.Storage) != 1 || plan.Storage[0].Collection.Key != "profiles" ||
		plan.Storage[0].Owner != plan.SourceAccount || plan.Storage[0].Revision != "" ||
		*plan.Storage[0].Policy != (StoragePolicy{Read: StorageReadOwner, ServerWriteOnly: true}) {
		t.Fatalf("unexpected object restore: %+v", plan.Storage)
	}
	if len(plan.SaveSlots) != 2 || plan.SaveSlots[0].Slot != 0 || string(plan.SaveSlots[0].Value) != `null` ||
		plan.SaveSlots[1].Slot != 63 || string(plan.SaveSlots[1].Value) != `[17,"旅人"]` {
		t.Fatalf("unexpected save-slot restore: %+v", plan.SaveSlots)
	}
	if plan.Wallets["hero-one"][GoldCurrency] != maxWalletBalance || plan.Wallets["hero-one"]["shard"] != 17 ||
		plan.Items["hero-one"]["ore"] != maxImportedItemQuantity ||
		plan.Items["hero-one"]["used"] != 0 || len(plan.Items["hero-one"]) != 2 ||
		!bytes.Equal(plan.GameData, []byte(`{"farm_world":{"plots":{}}}`)) {
		t.Fatalf("unexpected asset balance or game-specific data: %+v", plan)
	}

	archive.Characters = []json.RawMessage{}
	archive.StorageObjects = []json.RawMessage{}
	archive.SaveSlots = []json.RawMessage{}
	archive.Wallets = []json.RawMessage{}
	archive.Items = []json.RawMessage{}
	empty, err := api.prepareAccountImport(marshalAccountImportFixture(t, archive))
	if err != nil || len(empty.Characters)+len(empty.Storage)+len(empty.SaveSlots)+len(empty.Wallets)+len(empty.Items) != 0 {
		t.Fatalf("empty archive sections are valid replacement sets: %+v (%v)", empty, err)
	}
}

func TestPrepareAccountImportRejectsInvalidRestoreData(t *testing.T) {
	api := importPlannerFixture()
	tests := map[string]func(*AccountExport){
		"obsolete format": func(a *AccountExport) { a.FormatVersion = 0 },
		"staff archive":   func(a *AccountExport) { a.Account.Role = Operator },
		"null storage":    func(a *AccountExport) { a.StorageObjects = nil },
		"null save slots": func(a *AccountExport) { a.SaveSlots = nil },
		"null wallets":    func(a *AccountExport) { a.Wallets = nil },
		"duplicate character ID": func(a *AccountExport) {
			a.Characters = append(a.Characters, json.RawMessage(`{"id":"hero-one","name":"Two","template":"vanguard","save":{"format_version":1,"data":{}}}`))
		},
		"unknown template": func(a *AccountExport) {
			a.Characters[0] = json.RawMessage(`{"id":"hero-one","name":"One","template":"unknown","save":{"format_version":1,"data":{}}}`)
		},
		"unsupported character save": func(a *AccountExport) {
			a.Characters[0] = json.RawMessage(`{"id":"hero-one","name":"One","template":"vanguard","save":{"format_version":2,"data":{}}}`)
		},
		"unregistered collection": func(a *AccountExport) {
			a.StorageObjects[0] = json.RawMessage(`{"collection":"unknown","key":"config","format_version":1,"value":{"level":1},"read_access":1,"server_write_only":true}`)
		},
		"incompatible storage schema": func(a *AccountExport) {
			a.StorageObjects[0] = json.RawMessage(`{"collection":"profiles","key":"config","format_version":1,"value":{"level":"high"},"read_access":1,"server_write_only":true}`)
		},
		"invalid object permission": func(a *AccountExport) {
			a.StorageObjects[0] = json.RawMessage(`{"collection":"profiles","key":"config","format_version":1,"value":{"level":1},"read_access":3,"server_write_only":false}`)
		},
		"missing write permission": func(a *AccountExport) {
			a.StorageObjects[0] = json.RawMessage(`{"collection":"profiles","key":"config","format_version":1,"value":{"level":1},"read_access":1}`)
		},
		"duplicate storage object": func(a *AccountExport) { a.StorageObjects = append(a.StorageObjects, a.StorageObjects[0]) },
		"duplicate save slot":      func(a *AccountExport) { a.SaveSlots = append(a.SaveSlots, a.SaveSlots[0]) },
		"invalid save slot number": func(a *AccountExport) {
			a.SaveSlots[0] = json.RawMessage(`{"slot":64,"value":null}`)
		},
		"missing save slot number": func(a *AccountExport) {
			a.SaveSlots[0] = json.RawMessage(`{"value":null}`)
		},
		"missing save slot value": func(a *AccountExport) {
			a.SaveSlots[0] = json.RawMessage(`{"slot":5}`)
		},
		"nonportable save slot field": func(a *AccountExport) {
			a.SaveSlots[0] = json.RawMessage(`{"slot":5,"value":{},"revision":"portable"}`)
		},
		"oversized save slot": func(a *AccountExport) {
			a.SaveSlots[0] = json.RawMessage(`{"slot":5,"value":"` + strings.Repeat("x", storage.MaxSaveSlotBytes) + `"}`)
		},
		"storage collection limit": func(a *AccountExport) {
			for i := range maxObjectsPerOwner {
				a.StorageObjects = append(a.StorageObjects, json.RawMessage(fmt.Sprintf(
					`{"collection":"profiles","key":"key-%d","format_version":1,"value":{"level":1},"read_access":1,"server_write_only":false}`, i)))
			}
		},
		"foreign wallet": func(a *AccountExport) {
			a.Wallets[0] = json.RawMessage(`{"character_id":"other-player","currency":"gold","balance":1}`)
		},
		"overflowing wallet": func(a *AccountExport) {
			a.Wallets[0] = json.RawMessage(`{"character_id":"hero-one","currency":"shard","balance":1000000000001}`)
		},
		"zero balance row": func(a *AccountExport) {
			a.Wallets[0] = json.RawMessage(`{"character_id":"hero-one","currency":"shard","balance":0}`)
		},
		"missing wallet value": func(a *AccountExport) {
			a.Wallets[0] = json.RawMessage(`{"character_id":"hero-one","currency":"gold"}`)
		},
		"invalid currency": func(a *AccountExport) {
			a.Wallets[0] = json.RawMessage(`{"character_id":"hero-one","currency":"a b","balance":1}`)
		},
		"reserved gold slot counts even if empty": func(a *AccountExport) {
			a.Wallets = nil
			for i := range maxWalletCurrencies {
				a.Wallets = append(a.Wallets, json.RawMessage(fmt.Sprintf(
					`{"character_id":"hero-one","currency":"token-%d","balance":1}`, i)))
			}
		},
		"duplicate wallet": func(a *AccountExport) { a.Wallets = append(a.Wallets, a.Wallets[0]) },
		"foreign item": func(a *AccountExport) {
			a.Items[0] = json.RawMessage(`{"character_id":"other-player","item_key":"ore","quantity":1}`)
		},
		"fractional item": func(a *AccountExport) {
			a.Items[0] = json.RawMessage(`{"character_id":"hero-one","item_key":"ore","quantity":1.5}`)
		},
		"duplicate item": func(a *AccountExport) { a.Items = append(a.Items, a.Items[1]) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			archive := accountImportArchiveFixture()
			mutate(&archive)
			if _, err := api.prepareAccountImport(marshalAccountImportFixture(t, archive)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("expected ErrInvalid, got %v", err)
			}
		})
	}
	archive := marshalAccountImportFixture(t, accountImportArchiveFixture())
	unknownField := append([]byte(`{"legacy_wallet":[],`), archive[1:]...)
	if _, err := api.prepareAccountImport(unknownField); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown v1 section should fail, got %v", err)
	}
}

func importPlannerFixture() *API {
	return &API{
		templates: map[string]CharacterTemplate{"vanguard": {Key: "vanguard"}},
		collections: map[string]StorageCollection{"profiles": {Key: "profiles", Validate: func(data json.RawMessage) error {
			var value struct {
				Level int `json:"level"`
			}
			if !decodeAccountArchive(data, &value) || value.Level < 1 {
				return ErrInvalid
			}
			return nil
		}}},
	}
}

func accountImportArchiveFixture() AccountExport {
	return AccountExport{
		FormatVersion:      1,
		Account:            AccountExportProfile{ID: "player-one", DisplayName: " 旅人 ", Role: Player},
		PlatformIdentities: []json.RawMessage{json.RawMessage(`{"provider_key":"fixture","external_id":"historical"}`)},
		Characters: []json.RawMessage{json.RawMessage(
			`{"id":"hero-one","name":"One","template":"vanguard","save":{"format_version":1,"data":{"xp":17}},"revision":"1"}`)},
		StorageObjects: []json.RawMessage{json.RawMessage(
			`{"collection":"profiles","key":"config","format_version":1,"value":{"level":1},"read_access":1,"server_write_only":true}`)},
		SaveSlots: []json.RawMessage{json.RawMessage(`{"slot":0,"value":null}`), json.RawMessage(`{"slot":63,"value":[17,"旅人"]}`)},
		Wallets: []json.RawMessage{
			json.RawMessage(`{"character_id":"hero-one","currency":"gold","balance":1000000000000}`),
			json.RawMessage(`{"character_id":"hero-one","currency":"shard","balance":17}`),
		},
		Items: []json.RawMessage{
			json.RawMessage(`{"character_id":"hero-one","item_key":"ore","quantity":1000000000000}`),
			json.RawMessage(`{"character_id":"hero-one","item_key":"used","quantity":0}`),
		},
		Trades:   []json.RawMessage{json.RawMessage(`{"id":"old-trade"}`)},
		GameData: json.RawMessage(`{"farm_world":{"plots":{}}}`),
	}
}

func marshalAccountImportFixture(t *testing.T, archive AccountExport) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(archive)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
