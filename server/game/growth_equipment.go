package game

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errEquipmentLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "equipment_level_max",
	Message: "this equipment has no further levels"}

func (s *Service) registerEquipmentManagementRoutes(a PlayerRoutes, path string) {
	for _, action := range []string{"destroy", "upgrade"} {
		a.Protect("POST "+path+"/equipment/{instance}/"+action, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
			instance := r.PathValue("instance")
			if !keys.Valid(instance, 64) {
				return postgres.ErrInvalid
			}
			result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
				Character: r.PathValue("character"), Operation: "equipment-" + action, Item: instance,
			})
			return httpjson.OK(w, result, err)
		})
	}
}

func (g characterGrowth) validateEquipment() error {
	for slot, id := range g.Equipment {
		if !keys.Valid(slot, 32) || !keys.Valid(id, 64) {
			return errors.New("character equipment references an invalid slot or instance")
		}
	}
	return nil
}

func readGrowthEquipment(ctx context.Context, db worldStateReader, character characters.Profile, all bool) (growthSave, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthSave{}, err
	}
	var ids []string
	if !all {
		ids = slices.Collect(maps.Values(saved.Growth.Equipment))
		if len(ids) == 0 {
			return saved, nil
		}
	}
	owner, _, err := assets.InventoryOwner(ctx, db, character.ID)
	if err != nil {
		return growthSave{}, err
	}
	items, err := assets.ReadEquipment(ctx, db, owner, ids)
	if err != nil {
		return growthSave{}, err
	}
	saved.Growth.Owned = make(map[string]assets.Equipment, len(items))
	for _, item := range items {
		saved.Growth.Owned[item.ID] = item
	}
	return saved, nil
}

func (g GrowthRules) equippedItems(growth characterGrowth) []growthGear {
	result := make([]growthGear, 0, len(growth.Equipment))
	for _, spec := range g.Equipment {
		id := growth.Equipment[spec.Slot]
		item := growth.Owned[id]
		if id != "" && item.Item == spec.Key {
			result = append(result, growthGear{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, InstanceID: id, Level: item.Level})
		}
	}
	return result
}

func (g GrowthRules) projectEquipmentOptions(view *growthView, growth characterGrowth, materials map[string]int64) {
	byTemplate := make(map[string]string, len(growth.Owned))
	for _, id := range slices.Sorted(maps.Keys(growth.Owned)) {
		owned := growth.Owned[id]
		if byTemplate[owned.Item] == "" {
			byTemplate[owned.Item] = id
		}
	}
	for _, id := range view.Equipment {
		byTemplate[id.Item] = id.InstanceID
	}
	for _, spec := range g.Equipment {
		id := byTemplate[spec.Key]
		owned := growth.Owned[id]
		option := growthGearOption{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, Material: spec.Cost.Key,
			Quantity: spec.Cost.Quantity, Owned: id != "", InstanceID: id, Level: owned.Level,
			Available: id != "" || materials[spec.Cost.Key] >= spec.Cost.Quantity}
		if upgrade := spec.Upgrade; id != "" && upgrade.MaxLevel > owned.Level {
			option.Upgrade = &growthGearUpgrade{Material: upgrade.Cost.Key, Quantity: upgrade.Cost.Quantity,
				Available: materials[upgrade.Cost.Key] >= upgrade.Cost.Quantity}
		}
		view.Options = append(view.Options, option)
	}
}

func (s *Service) equipGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, request growthRequest) (growthView, error) {
	saved, err := readGrowthEquipment(ctx, tx, character, true)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	if request.Item == "" {
		if growth.Equipment[request.Slot] == "" && !slices.ContainsFunc(s.growth.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == request.Slot }) {
			return growthView{}, postgres.ErrInvalid
		}
		delete(growth.Equipment, request.Slot)
	} else {
		instance := ""
		key := request.Item
		if owned, found := growth.Owned[request.Item]; found {
			key, instance = owned.Item, request.Item
		}
		spec, found := s.growth.equipment(key)
		if !found || spec.Slot != request.Slot {
			return growthView{}, postgres.ErrInvalid
		}
		if current := growth.Equipment[request.Slot]; instance == "" && growth.Owned[current].Item == key {
			instance = current
		}
		if instance == "" {
			for _, id := range slices.Sorted(maps.Keys(growth.Owned)) {
				if growth.Owned[id].Item == key {
					instance = id
					break
				}
			}
		}
		if instance == "" {
			writer, err := spendGrowthMaterial(ctx, tx, character, receipt, spec.Cost)
			if err != nil {
				return growthView{}, err
			}
			item, err := writer.CraftEquipment(ctx, spec.Key, receipt)
			if err != nil {
				return growthView{}, inventoryError(err)
			}
			instance = item.ID
		}
		if growth.Equipment == nil {
			growth.Equipment = make(map[string]string)
		}
		growth.Equipment[spec.Slot] = instance
	}
	updated, err := writeGrowthSave(ctx, tx, character, growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}

func (s *Service) changeOwnedEquipment(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, request growthRequest) (growthView, error) {
	writer, err := assets.LockCharacterTx(ctx, tx, character.ID)
	if err != nil {
		return growthView{}, err
	}
	if request.Operation == "equipment-destroy" {
		if err := s.destroyEquipmentInstance(ctx, tx, writer, character.AccountID, request.Item, "growth/"+receipt); err != nil {
			return growthView{}, err
		}
		character, err = characters.ReadOwned(ctx, tx, character.AccountID, character.ID)
		if err != nil {
			return growthView{}, err
		}
	} else {
		owned, err := writer.Equipment(ctx, request.Item)
		if err != nil {
			return growthView{}, err
		}
		spec, found := s.growth.equipment(owned.Item)
		if !found || owned.Level >= spec.Upgrade.MaxLevel {
			return growthView{}, errEquipmentLevel
		}
		if _, err := spendGrowthMaterial(ctx, tx, character, receipt, spec.Upgrade.Cost); err != nil {
			return growthView{}, err
		}
		if err := writer.UpgradeEquipment(ctx, request.Item, spec.Upgrade.MaxLevel); err != nil {
			return growthView{}, err
		}
	}
	return s.growthView(ctx, tx, character)
}

func (s *Service) destroyEquipmentInstance(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, instance, receipt string) error {
	destroyed, err := writer.DestroyEquipment(ctx, instance, receipt)
	if err != nil || !destroyed {
		return err
	}
	ids, err := characters.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	for _, id := range ids {
		character, err := characters.ReadOwned(ctx, tx, account, id)
		if err != nil {
			return err
		}
		saved, err := readGrowthSave(character)
		if err != nil {
			return err
		}
		changed := false
		for slot, id := range saved.Growth.Equipment {
			if id == instance {
				delete(saved.Growth.Equipment, slot)
				changed = true
			}
		}
		if changed {
			if _, err := writeGrowthSave(ctx, tx, character, saved.Growth); err != nil {
				return err
			}
		}
	}
	return nil
}
