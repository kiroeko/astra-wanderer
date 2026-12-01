package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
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
	templates := make(map[string]bool, len(g.Owned))
	for id, owned := range g.Owned {
		if !keys.Valid(id, 64) || !keys.Valid(owned.Item, 64) || templates[owned.Item] || owned.Level < 1 || owned.Level > 10_000 {
			return errors.New("invalid owned equipment")
		}
		templates[owned.Item] = true
	}
	for id, preset := range g.Presets {
		if !keys.Valid(id, 64) || !validEquipmentPresetName(preset.Name) {
			return errors.New("invalid equipment preset")
		}
		for slot, id := range preset.Slots {
			if !keys.Valid(slot, 32) || g.Owned[id].Item == "" {
				return errors.New("equipment preset references an invalid slot or instance")
			}
		}
	}
	return nil
}

func resolveEquipmentPreset(ctx context.Context, tx *sql.Tx, character characters.Profile, growth characterGrowth, id string) (string, equipmentPreset, error) {
	if id == "" {
		active, err := readFormation(ctx, tx, character.AccountID, "")
		if err != nil && !postgres.IsMissing(err) {
			return "", equipmentPreset{}, err
		}
		id = active.EquipmentPresets[character.ID]
		if id == "" {
			id = defaultEquipmentPreset
		}
	}
	preset, found := growth.equipmentPreset(id)
	if !found {
		return "", equipmentPreset{}, postgres.ErrNotFound
	}
	return id, preset, nil
}

func (g GrowthRules) projectEquipment(view *growthView, growth characterGrowth, preset equipmentPreset, materials map[string]int64) {
	byTemplate := make(map[string]string, len(growth.Owned))
	for id, owned := range growth.Owned {
		byTemplate[owned.Item] = id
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
		if id != "" && preset.Slots[spec.Slot] == id {
			view.Equipment = append(view.Equipment, growthGear{Slot: spec.Slot, Item: spec.Key, Name: spec.Name,
				InstanceID: id, Level: owned.Level})
		}
	}
}

func (s *Service) equipGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, request growthRequest) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	id, preset, err := resolveEquipmentPreset(ctx, tx, character, growth, request.Preset)
	if err != nil {
		return growthView{}, err
	}
	if request.Item == "" {
		if preset.Slots[request.Slot] == "" && !slices.ContainsFunc(s.growth.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == request.Slot }) {
			return growthView{}, postgres.ErrInvalid
		}
		delete(preset.Slots, request.Slot)
	} else {
		spec, found := s.growth.equipment(request.Item)
		if !found || spec.Slot != request.Slot {
			return growthView{}, postgres.ErrInvalid
		}
		var instance string
		for id, owned := range growth.Owned {
			if owned.Item == spec.Key {
				instance = id
				break
			}
		}
		if instance == "" {
			if _, err := spendGrowthMaterial(ctx, tx, character, receipt, spec.Cost); err != nil {
				return growthView{}, err
			}
			instance = rand.Text()
			if growth.Owned == nil {
				growth.Owned = make(map[string]equipmentInstance)
			}
			growth.Owned[instance] = equipmentInstance{Item: spec.Key, Level: 1}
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
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	owned, found := growth.Owned[request.Item]
	if !found {
		return growthView{}, postgres.ErrNotFound
	}
	if request.Operation == "equipment-destroy" {
		delete(growth.Owned, request.Item)
		for _, preset := range growth.Presets {
			for slot, instance := range preset.Slots {
				if instance == request.Item {
					delete(preset.Slots, slot)
				}
			}
		}
	} else {
		spec, found := s.growth.equipment(owned.Item)
		if !found || owned.Level >= spec.Upgrade.MaxLevel {
			return growthView{}, errEquipmentLevel
		}
		if _, err := spendGrowthMaterial(ctx, tx, character, receipt, spec.Upgrade.Cost); err != nil {
			return growthView{}, err
		}
		owned.Level++
		growth.Owned[request.Item] = owned
	}
	return s.saveEquipmentGrowth(ctx, tx, character, growth, request.Preset)
}

func (s *Service) saveEquipmentGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, growth characterGrowth, preset string) (growthView, error) {
	updated, err := writeGrowthSave(ctx, tx, character, growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated, preset)
}
