package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"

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
	a.Protect("POST "+path+"/equipment/presets", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct{ Name string }
		if err := httpjson.Read(w, r, &input); err != nil || !validEquipmentPresetName(input.Name) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "equipment-preset", Name: input.Name,
		})
		return httpjson.OK(w, result, err)
	})
	for _, action := range []string{"destroy", "upgrade"} {
		a.Protect("POST "+path+"/equipment/{instance}/"+action, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
			instance, preset := r.PathValue("instance"), r.URL.Query().Get("equipment_preset")
			if !keys.Valid(instance, 64) || preset != "" && !keys.Valid(preset, 64) {
				return postgres.ErrInvalid
			}
			result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
				Character: r.PathValue("character"), Operation: "equipment-" + action, Item: instance, Preset: preset,
			})
			return httpjson.OK(w, result, err)
		})
	}
}

func validEquipmentPresetName(name string) bool {
	return keys.ValidDisplayName(name) && name == strings.TrimSpace(name)
}

func (g characterGrowth) validateEquipment() error {
	for id, preset := range g.Presets {
		if !keys.Valid(id, 64) || !validEquipmentPresetName(preset.Name) {
			return errors.New("invalid equipment preset")
		}
		for slot, id := range preset.Slots {
			if !keys.Valid(slot, 32) || !keys.Valid(id, 64) {
				return errors.New("equipment preset references an invalid slot or instance")
			}
		}
	}
	return nil
}

func readGrowthEquipment(ctx context.Context, db worldStateReader, character characters.Profile, all bool, extra map[string]string) (growthSave, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthSave{}, err
	}
	var ids []string
	if !all {
		for _, preset := range saved.Growth.Presets {
			ids = append(ids, slices.Collect(maps.Values(preset.Slots))...)
		}
		ids = append(ids, slices.Collect(maps.Values(extra))...)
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
	saved.Growth.Owned = make(map[string]equipmentInstance, len(items))
	for _, item := range items {
		saved.Growth.Owned[item.ID] = equipmentInstance{Item: item.Item, Level: item.Level}
	}
	return saved, nil
}

func resolveEquipmentPreset(growth characterGrowth, id string) (string, equipmentPreset, error) {
	if id == "" {
		id = defaultEquipmentPreset
	}
	preset, found := growth.equipmentPreset(id)
	if !found {
		return "", equipmentPreset{}, postgres.ErrNotFound
	}
	return id, preset, nil
}

func (rules GrowthRules) teamEquipment(growth characterGrowth, overrides map[string]string) (equipmentPreset, error) {
	preset, _ := growth.equipmentPreset(defaultEquipmentPreset)
	if len(overrides) == 0 {
		return preset, nil
	}
	preset.Slots = maps.Clone(preset.Slots)
	if preset.Slots == nil {
		preset.Slots = make(map[string]string)
	}
	for slot, instance := range overrides {
		if instance == "" {
			if !slices.ContainsFunc(rules.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == slot }) {
				return equipmentPreset{}, postgres.ErrInvalid
			}
			delete(preset.Slots, slot)
			continue
		}
		spec, found := rules.equipment(growth.Owned[instance].Item)
		if !found || spec.Slot != slot {
			return equipmentPreset{}, postgres.ErrInvalid
		}
		preset.Slots[slot] = instance
	}
	return preset, nil
}

func (s *Service) validateTeamEquipment(ctx context.Context, db worldStateReader, account string, members []string,
	overrides map[string]map[string]string) error {
	for id, slots := range overrides {
		if !slices.Contains(members, id) || len(slots) == 0 {
			return postgres.ErrInvalid
		}
		character, err := characters.ReadOwned(ctx, db, account, id)
		if err != nil {
			return err
		}
		save, err := readGrowthEquipment(ctx, db, character, false, slots)
		if err != nil {
			return err
		}
		if _, err := s.growth.teamEquipment(save.Growth, slots); err != nil {
			return err
		}
	}
	return nil
}

func clearTeamEquipment(ctx context.Context, tx *sql.Tx, character characters.Profile, instance string) error {
	if _, err := tx.ExecContext(ctx, `UPDATE player_formations f SET equipment_overrides=jsonb_set(equipment_overrides, ARRAY[$2::text],
		(SELECT jsonb_object_agg(key,CASE WHEN value=$3 THEN '' ELSE value END)
		 FROM jsonb_each_text(f.equipment_overrides->$2::text)))
		WHERE account_id=$1 AND EXISTS(SELECT 1 FROM jsonb_each_text(f.equipment_overrides->$2::text) WHERE value=$3)`,
		character.AccountID, character.ID, instance); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE dungeon_lineups d SET selection=jsonb_set(selection, ARRAY['equipment_overrides',$2::text],
		(SELECT jsonb_object_agg(key,CASE WHEN value=$3 THEN '' ELSE value END)
		 FROM jsonb_each_text(d.selection->'equipment_overrides'->$2::text)))
		WHERE account_id=$1 AND EXISTS(SELECT 1 FROM jsonb_each_text(d.selection->'equipment_overrides'->$2::text) WHERE value=$3)`,
		character.AccountID, character.ID, instance)
	return err
}

func (g GrowthRules) equippedItems(growth characterGrowth, preset equipmentPreset) []growthGear {
	result := make([]growthGear, 0, len(preset.Slots))
	for _, spec := range g.Equipment {
		id := preset.Slots[spec.Slot]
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
	saved, err := readGrowthEquipment(ctx, tx, character, true, nil)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	id, preset, err := resolveEquipmentPreset(growth, request.Preset)
	if err != nil {
		return growthView{}, err
	}
	if request.Item == "" {
		if preset.Slots[request.Slot] == "" && !slices.ContainsFunc(s.growth.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == request.Slot }) {
			return growthView{}, postgres.ErrInvalid
		}
		delete(preset.Slots, request.Slot)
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
		if current := preset.Slots[request.Slot]; instance == "" && growth.Owned[current].Item == key {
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
		if preset.Slots == nil {
			preset.Slots = make(map[string]string)
		}
		preset.Slots[spec.Slot] = instance
	}
	if growth.Presets == nil {
		growth.Presets = make(map[string]equipmentPreset)
	}
	growth.Presets[id] = preset
	return s.saveEquipmentGrowth(ctx, tx, character, growth, id)
}

func (s *Service) createEquipmentPreset(ctx context.Context, tx *sql.Tx, character characters.Profile, name string) (growthView, error) {
	if !validEquipmentPresetName(name) {
		return growthView{}, postgres.ErrInvalid
	}
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	if growth.Presets == nil {
		growth.Presets = make(map[string]equipmentPreset)
	}
	id := rand.Text()
	growth.Presets[id] = equipmentPreset{Name: name}
	return s.saveEquipmentGrowth(ctx, tx, character, growth, id)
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
	return s.growthView(ctx, tx, character, request.Preset)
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
		if err := clearTeamEquipment(ctx, tx, character, instance); err != nil {
			return err
		}
		saved, err := readGrowthSave(character)
		if err != nil {
			return err
		}
		changed := false
		for _, preset := range saved.Growth.Presets {
			for slot, id := range preset.Slots {
				if id == instance {
					delete(preset.Slots, slot)
					changed = true
				}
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

func (s *Service) saveEquipmentGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, growth characterGrowth, preset string) (growthView, error) {
	updated, err := writeGrowthSave(ctx, tx, character, growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated, preset)
}
