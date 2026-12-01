package backend

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/application/accountrestore"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"

	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
)

const maxImportedItemQuantity = 1_000_000_000_000

type accountImportPlan struct {
	SourceAccount string
	DisplayName   string
	Characters    []characters.RestoreSnapshot
	Storage       []StorageWriteRequest
	SaveSlots     []accountImportSaveSlot
	Wallets       map[string]WalletAmounts
	Items         map[string]map[string]int64
	GameData      json.RawMessage
	Skipped       []string
}

type accountImportSaveSlot = storage.SaveSlotSnapshot

func (plan accountImportPlan) snapshot() accountrestore.Snapshot {
	return accountrestore.Snapshot{
		DisplayName: plan.DisplayName, Characters: plan.Characters, Objects: plan.Storage,
		SaveSlots: plan.SaveSlots, Wallets: plan.Wallets, Items: plan.Items,
	}
}

func (a *API) prepareAccountImport(archive json.RawMessage) (accountImportPlan, error) {
	var input AccountExport
	if !decodeAccountArchive(archive, &input) || input.FormatVersion != 1 ||
		!ValidKey(input.Account.ID, 64) || input.Account.Role != Player {
		return accountImportPlan{}, ErrInvalid
	}
	displayName := strings.TrimSpace(input.Account.DisplayName)
	if !validName(displayName) || input.Characters == nil || input.StorageObjects == nil ||
		input.Wallets == nil || input.Items == nil || len(input.Characters) > maxCharactersPerAccount ||
		a.disableAccountSaveSlots && len(input.SaveSlots) != 0 || !a.disableAccountSaveSlots && input.SaveSlots == nil {
		return accountImportPlan{}, ErrInvalid
	}
	plan := accountImportPlan{
		SourceAccount: input.Account.ID,
		DisplayName:   displayName,
		GameData:      input.GameData,
		Skipped:       make([]string, 0),
	}
	totalRows := 0
	for _, section := range input.sections() {
		rows := len(*section.destination)
		totalRows += rows
		switch section.name {
		case "characters", "storage_objects", "save_slots", "wallets", "items":
		default:
			if rows != 0 {
				plan.Skipped = append(plan.Skipped, section.name)
			}
		}
	}
	if totalRows > maxAccountExportRows {
		return accountImportPlan{}, ErrInvalid
	}
	owners, err := a.planImportedCharacters(&plan, input.Characters)
	if err != nil {
		return accountImportPlan{}, err
	}
	if err := a.planImportedStorage(&plan, input.StorageObjects); err != nil {
		return accountImportPlan{}, err
	}
	if err := planImportedSaveSlots(&plan, input.SaveSlots); err != nil {
		return accountImportPlan{}, err
	}
	if err := planImportedBalances(&plan, owners, input.Wallets, input.Items); err != nil {
		return accountImportPlan{}, err
	}
	return plan, nil
}

func decodeAccountArchive(data json.RawMessage, destination any) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(destination) == nil && decoder.Decode(new(any)) == io.EOF
}

func planImportedSaveSlots(plan *accountImportPlan, rows []json.RawMessage) error {
	seen := make(map[int]bool)
	for index, row := range rows {
		var entry struct {
			Slot  *int            `json:"slot"`
			Value json.RawMessage `json:"value"`
		}
		if !decodeAccountArchive(row, &entry) || entry.Slot == nil || !storage.ValidSaveSlotNumber(*entry.Slot) || seen[*entry.Slot] {
			return invalidAccountImportRow("save_slots", index)
		}
		if _, err := storage.CompactSaveSlot(entry.Value); err != nil {
			return invalidAccountImportRow("save_slots", index)
		}
		seen[*entry.Slot] = true
		plan.SaveSlots = append(plan.SaveSlots, accountImportSaveSlot{Slot: *entry.Slot, Value: entry.Value})
	}
	return nil
}

func (a *API) planImportedCharacters(plan *accountImportPlan, rows []json.RawMessage) (map[string]bool, error) {
	plan.Characters = make([]characters.RestoreSnapshot, 0, len(rows))
	ids := make(map[string]bool, len(rows))
	names := make(map[string]bool, len(rows))
	for index, row := range rows {
		var entry struct {
			ID        string          `json:"id"`
			Name      string          `json:"name"`
			Template  string          `json:"template"`
			Save      json.RawMessage `json:"save"`
			Revision  string          `json:"revision"`
			CreatedAt time.Time       `json:"created_at"`
			UpdatedAt time.Time       `json:"updated_at"`
		}
		if !decodeAccountArchive(row, &entry) {
			return nil, invalidAccountImportRow("characters", index)
		}
		name := strings.TrimSpace(entry.Name)
		_, templateExists := a.templates[entry.Template]
		if !ValidKey(entry.ID, 64) || !validName(name) || !templateExists || ids[entry.ID] || names[name] {
			return nil, invalidAccountImportRow("characters", index)
		}
		var saved CharacterSave
		if !decodeAccountArchive(entry.Save, &saved) || saved.FormatVersion != characters.SaveFormat {
			return nil, invalidAccountImportRow("characters", index)
		}
		encoded, err := EncodeSave(saved.Data)
		if err != nil {
			return nil, invalidAccountImportRow("characters", index)
		}
		ids[entry.ID], names[name] = true, true
		plan.Characters = append(plan.Characters, characters.RestoreSnapshot{
			ID: entry.ID, Name: name, Template: entry.Template, Save: encoded,
		})
	}
	return ids, nil
}

func (a *API) planImportedStorage(plan *accountImportPlan, rows []json.RawMessage) error {
	plan.Storage = make([]StorageWriteRequest, 0, len(rows))
	refs := make(map[StorageObjectRef]bool, len(rows))
	counts := make(map[string]int)
	for index, row := range rows {
		var entry struct {
			Collection      string             `json:"collection"`
			Key             string             `json:"key"`
			FormatVersion   uint32             `json:"format_version"`
			Revision        string             `json:"revision"`
			Value           json.RawMessage    `json:"value"`
			ReadAccess      *StorageReadAccess `json:"read_access"`
			ServerWriteOnly *bool              `json:"server_write_only"`
		}
		if !decodeAccountArchive(row, &entry) || entry.FormatVersion != storageFormat ||
			entry.ReadAccess == nil || entry.ServerWriteOnly == nil {
			return invalidAccountImportRow("storage_objects", index)
		}
		collection, known := a.collections[entry.Collection]
		write := StorageWriteRequest{
			Collection: collection, Owner: plan.SourceAccount, Key: entry.Key, Value: entry.Value,
			Policy: &StoragePolicy{Read: *entry.ReadAccess, ServerWriteOnly: *entry.ServerWriteOnly},
		}
		ref := write.ObjectRef()
		if !known || !ref.Valid() || refs[ref] || counts[entry.Collection] >= maxObjectsPerOwner ||
			storage.ValidateWrite(write) != nil {
			return invalidAccountImportRow("storage_objects", index)
		}
		refs[ref] = true
		counts[entry.Collection]++
		plan.Storage = append(plan.Storage, write)
	}
	return nil
}

func planImportedBalances(plan *accountImportPlan, characters map[string]bool, wallets, items []json.RawMessage) error {
	plan.Wallets = make(map[string]WalletAmounts, len(characters))
	for index, row := range wallets {
		var entry struct {
			CharacterID string `json:"character_id"`
			Currency    string `json:"currency"`
			Balance     int64  `json:"balance"`
		}
		if !decodeAccountArchive(row, &entry) || !characters[entry.CharacterID] ||
			!validCurrencyKey(entry.Currency) || entry.Balance <= 0 || entry.Balance > maxWalletBalance {
			return invalidAccountImportRow("wallets", index)
		}
		balances := plan.Wallets[entry.CharacterID]
		if balances == nil {
			balances = make(WalletAmounts)
			plan.Wallets[entry.CharacterID] = balances
		}
		// The current wallet always reserves one of its keys for gold.
		activeKeys := len(balances)
		if balances[GoldCurrency] == 0 {
			activeKeys++
		}
		if balances[entry.Currency] != 0 || (entry.Currency != GoldCurrency && activeKeys >= maxWalletCurrencies) {
			return invalidAccountImportRow("wallets", index)
		}
		balances[entry.Currency] = entry.Balance
	}
	plan.Items = make(map[string]map[string]int64, len(characters))
	for index, row := range items {
		var entry struct {
			CharacterID string `json:"character_id"`
			Key         string `json:"item_key"`
			Quantity    *int64 `json:"quantity"`
		}
		if !decodeAccountArchive(row, &entry) || !characters[entry.CharacterID] || !ValidKey(entry.Key, 64) ||
			entry.Quantity == nil || *entry.Quantity < 0 || *entry.Quantity > maxImportedItemQuantity {
			return invalidAccountImportRow("items", index)
		}
		stacks := plan.Items[entry.CharacterID]
		if stacks == nil {
			stacks = make(map[string]int64)
			plan.Items[entry.CharacterID] = stacks
		}
		if _, duplicate := stacks[entry.Key]; duplicate {
			return invalidAccountImportRow("items", index)
		}
		stacks[entry.Key] = *entry.Quantity
	}
	return nil
}

func invalidAccountImportRow(section string, index int) error {
	return fmt.Errorf("%s[%d]: %w", section, index, ErrInvalid)
}
