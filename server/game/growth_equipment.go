package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errEquipmentLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "equipment_level_max",
	Message: "this equipment has reached its current level limit"}
var errEquipmentRefinement = &httpapi.HTTPError{Status: http.StatusConflict, Code: "equipment_refinement_max",
	Message: "this light cone has reached maximum refinement"}

func (s *Service) registerEquipmentManagementRoutes(a PlayerRoutes, path string) {
	a.Protect("GET /v1/player-save/inventory/equipment/{instance}", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		result, err := s.growthEquipmentDetails(r.Context(), caller.ID, r.PathValue("instance"))
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/equipment/craft", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Item string `json:"item"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return err
		}
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "equipment-craft", Item: input.Item,
		})
		return httpjson.OK(w, result, err)
	})
	for _, action := range []string{"destroy", "upgrade", "breakthrough", "refine", "lock"} {
		a.Protect("POST "+path+"/equipment/{instance}/"+action, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
			request := growthRequest{Character: r.PathValue("character"), Operation: "equipment-" + action, Item: r.PathValue("instance")}
			if action == "upgrade" || action == "refine" || action == "lock" {
				var input struct {
					Materials []assets.ItemStack `json:"materials,omitempty"`
					Sources   []string           `json:"sources,omitempty"`
					Locked    *bool              `json:"locked,omitempty"`
				}
				if err := httpjson.Read(w, r, &input); err != nil {
					return err
				}
				request.Materials, request.Sources, request.Locked = input.Materials, input.Sources, input.Locked
			}
			result, err := s.mutatePlayerGrowth(r, caller, request)
			return httpjson.OK(w, result, err)
		})
	}
}

type equipmentGrowthView struct {
	growthGear
	MaterialExperience int64                   `json:"material_experience"`
	NextLevel          *leveling.LevelPrice    `json:"next_level,omitempty"`
	NextBreakthrough   *growthBreakthroughView `json:"next_breakthrough,omitempty"`
	RefinementGold     []int64                 `json:"refinement_gold,omitempty"`
}

func (s *Service) growthEquipmentDetails(ctx context.Context, account, instance string) (equipmentGrowthView, error) {
	if !keys.Valid(instance, 64) {
		return equipmentGrowthView{}, postgres.ErrInvalid
	}
	db := s.Store.DB()
	bag, err := assets.AccountBackpack(ctx, db, account)
	if err != nil {
		return equipmentGrowthView{}, err
	}
	items, err := assets.ReadEquipment(ctx, db, bag, []string{instance})
	if err != nil {
		return equipmentGrowthView{}, err
	}
	if len(items) == 0 {
		return equipmentGrowthView{}, postgres.ErrNotFound
	}
	item := items[0]
	spec, found := s.growth.equipment(item.Item)
	if !found {
		return equipmentGrowthView{}, postgres.ErrNotFound
	}
	progress, err := equipment.Decode(item, spec)
	if err != nil {
		return equipmentGrowthView{}, err
	}
	result := equipmentGrowthView{growthGear: describeEquipment(item, spec, progress),
		MaterialExperience: progress.MaterialExperience(spec)}
	prices := s.growth.equipmentPrices(spec)
	if item.Level < result.LevelLimit {
		result.NextLevel = &prices.Levels[item.Level-1]
	}
	if item.Category == assets.LightCone {
		if stage := progress.Breakthrough; stage < leveling.Stages {
			result.NextBreakthrough = &growthBreakthroughView{Level: result.LevelLimit, PlayerLevel: s.growth.BreakthroughPlayerLevels[stage],
				Materials: spec.Breakthroughs[stage], Gold: prices.BreakthroughGold[stage]}
		}
		for _, step := range spec.Refinement[progress.Refinement:] {
			result.RefinementGold = append(result.RefinementGold, step.Gold)
		}
	}
	return result, nil
}

func readGrowthEquipment(ctx context.Context, db worldStateReader, character characters.Profile, all bool) (roles.Save, error) {
	saved, err := roles.Read(character)
	if err != nil {
		return roles.Save{}, err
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
		return roles.Save{}, err
	}
	items, err := assets.ReadEquipment(ctx, db, owner, ids)
	if err != nil {
		return roles.Save{}, err
	}
	saved.Growth.Owned = make(map[string]assets.Equipment, len(items))
	for _, item := range items {
		saved.Growth.Owned[item.ID] = item
	}
	return saved, nil
}

func equipmentDetails(item assets.Equipment, spec equipment.Spec) (growthGear, error) {
	progress, err := equipment.Decode(item, spec)
	if err != nil {
		return growthGear{}, err
	}
	return describeEquipment(item, spec, progress), nil
}

func describeEquipment(item assets.Equipment, spec equipment.Spec, progress equipment.State) growthGear {
	result := growthGear{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, InstanceID: item.ID, Level: item.Level,
		LevelLimit: progress.Limit(item.Category), Experience: progress.Experience, Refinement: progress.Refinement,
		Rarity: spec.Rarity, Path: spec.Path, Locked: item.Locked}
	if progress.Relic != nil {
		result.Set = progress.Relic.Set
		result.Main, result.Sub = equipment.RollAffixes(*progress.Relic, item.ID, item.Level)
	}
	return result
}

func (g GrowthRules) equippedItems(growth roles.Growth) ([]growthGear, error) {
	result := make([]growthGear, 0, len(growth.Equipment))
	for _, slot := range equipment.SlotKeys() {
		id := growth.Equipment[slot]
		if id == "" {
			continue
		}
		item, found := growth.Owned[id]
		spec, known := g.equipment(item.Item)
		if !found || !known || spec.Slot != slot {
			return nil, postgres.ErrConflict
		}
		row, err := equipmentDetails(item, spec)
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, nil
}

func (g GrowthRules) projectEquipmentOptions(view *growthView, growth roles.Growth, template roles.TemplateSpec, materials map[string]int64) error {
	for _, id := range slices.Sorted(maps.Keys(growth.Owned)) {
		item := growth.Owned[id]
		spec, found := g.equipment(item.Item)
		if !found {
			continue
		}
		row, err := equipmentDetails(item, spec)
		if err != nil {
			return err
		}
		view.Options = append(view.Options, growthGearOption{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, Owned: true,
			Available: spec.Fits(template.Path), InstanceID: item.ID, Level: item.Level, Equipment: &row})
	}
	for _, spec := range g.Equipment {
		if spec.Cost.Quantity > 0 {
			view.Options = append(view.Options, growthGearOption{Slot: spec.Slot, Item: spec.Key, Name: spec.Name,
				Material: spec.Cost.Key, Quantity: spec.Cost.Quantity, Available: materials[spec.Cost.Key] >= spec.Cost.Quantity})
		}
	}
	return nil
}

func (s *Service) equipGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, _ string, request growthRequest) (growthView, error) {
	if !equipment.IsSlot(request.Slot) {
		return growthView{}, postgres.ErrInvalid
	}
	saved, err := roles.Read(character)
	if err != nil {
		return growthView{}, err
	}
	// A character that has never fought implicitly has their old maximum
	// health. Save it before equipment can change that maximum.
	health, err := combat.ReadHealth(ctx, tx, character.AccountID, character.ID)
	if err != nil {
		return growthView{}, err
	}
	if health == nil {
		before, err := s.ownedFormationProfile(ctx, tx, character.AccountID, character.ID)
		if err != nil {
			return growthView{}, err
		}
		if err := combat.WriteHealthTx(ctx, tx, character.AccountID, character.ID, *before.Profile.Attributes.MaxHealth); err != nil {
			return growthView{}, err
		}
	}
	if request.Item == "" {
		delete(saved.Growth.Equipment, request.Slot)
	} else {
		backpack, err := assets.LockCharacterTx(ctx, tx, character.ID)
		if err != nil {
			return growthView{}, err
		}
		item, err := backpack.Equipment(ctx, request.Item)
		if err != nil {
			return growthView{}, err
		}
		spec, found := s.growth.equipment(item.Item)
		template, _ := s.templates.Lookup(character.Template)
		if !found || spec.Slot != request.Slot || !spec.Fits(template.Path) {
			return growthView{}, postgres.ErrInvalid
		}
		if _, err := equipment.Decode(item, spec); err != nil {
			return growthView{}, err
		}
		if err := releaseEquipment(ctx, tx, character.AccountID, []string{item.ID}, character.ID); err != nil {
			return growthView{}, err
		}
		item.Locked = true
		if err := backpack.SaveEquipment(ctx, item); err != nil {
			return growthView{}, err
		}
		if saved.Growth.Equipment == nil {
			saved.Growth.Equipment = make(map[string]string)
		}
		saved.Growth.Equipment[spec.Slot] = item.ID
	}
	updated, err := roles.WriteGrowthTx(ctx, tx, character, saved.Growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}

func (s *Service) craftGrowthEquipment(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt, key string) (growthGear, error) {
	spec, found := s.growth.equipment(key)
	if !found || spec.Cost.Quantity <= 0 {
		return growthGear{}, postgres.ErrInvalid
	}
	writer, err := spendGrowthMaterial(ctx, tx, character, receipt, spec.Cost)
	if err != nil {
		return growthGear{}, err
	}
	item, err := writer.CraftEquipment(ctx, spec.Key, receipt, spec.AssetDefinition())
	if err != nil {
		return growthGear{}, backpack.HTTPError(err)
	}
	return equipmentDetails(item, spec)
}

func (s *Service) changeOwnedEquipment(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, request growthRequest) (growthView, error) {
	writer, err := assets.LockCharacterTx(ctx, tx, character.ID)
	if err != nil {
		return growthView{}, err
	}
	if request.Operation == "equipment-destroy" {
		if err := s.destroyEquipmentInstance(ctx, tx, writer, character.AccountID, request.Item, receipt); err != nil {
			return growthView{}, err
		}
		return s.readGrowthAfterEquipment(ctx, tx, character)
	}
	item, err := writer.Equipment(ctx, request.Item)
	if err != nil {
		return growthView{}, err
	}
	spec, found := s.growth.equipment(item.Item)
	if !found {
		return growthView{}, postgres.ErrInvalid
	}
	progress, err := equipment.Decode(item, spec)
	if err != nil {
		return growthView{}, err
	}
	var change *assets.Delivery
	switch request.Operation {
	case "equipment-lock":
		if request.Locked == nil {
			return growthView{}, postgres.ErrInvalid
		}
		item.Locked = *request.Locked
	case "equipment-upgrade":
		change, err = s.upgradeEquipment(ctx, tx, writer, character, receipt, request, &item, &progress, spec)
	case "equipment-breakthrough":
		err = s.breakEquipmentLimit(ctx, tx, character, receipt, item, &progress, spec)
	case "equipment-refine":
		err = s.refineEquipment(ctx, tx, writer, character, receipt, request, item, &progress, spec)
	default:
		err = postgres.ErrInvalid
	}
	if err != nil {
		return growthView{}, err
	}
	item.Data, err = json.Marshal(progress)
	if err != nil {
		return growthView{}, err
	}
	if err := writer.SaveEquipment(ctx, item); err != nil {
		return growthView{}, err
	}
	view, err := s.readGrowthAfterEquipment(ctx, tx, character)
	view.Change = change
	return view, err
}

func (s *Service) readGrowthAfterEquipment(ctx context.Context, tx *sql.Tx, character characters.Profile) (growthView, error) {
	updated, err := characters.ReadOwned(ctx, tx, character.AccountID, character.ID)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}

func (s *Service) upgradeEquipment(ctx context.Context, tx *sql.Tx, writer assets.Writer, character characters.Profile, receipt string,
	request growthRequest, item *assets.Equipment, progress *equipment.State, spec equipment.Spec) (*assets.Delivery, error) {
	limit := progress.Limit(item.Category)
	if item.Level >= limit {
		return nil, errEquipmentLevel
	}
	materials := s.growth.materials(string(item.Category))
	experience, err := leveling.ExperienceFrom(materials, request.Materials)
	if err != nil {
		return nil, postgres.ErrInvalid
	}
	for _, id := range request.Sources {
		source, err := equipmentMaterial(ctx, writer, *item, id)
		if err != nil {
			return nil, err
		}
		definition, found := s.growth.equipment(source.Item)
		if !found {
			return nil, postgres.ErrInvalid
		}
		state, err := equipment.Decode(source, definition)
		if err != nil {
			return nil, err
		}
		experience += state.MaterialExperience(definition)
	}
	if experience < 1 || experience > leveling.MaxExperience {
		return nil, postgres.ErrInvalid
	}
	upgrade, advanced := progress.Levels(*item).PlanUpgrade(s.growth.equipmentPrices(spec), limit, experience, materials)
	if !advanced {
		return nil, errNoLevelGain
	}
	if _, err := spendGrowthBundle(ctx, tx, character, receipt, upgrade.Gold, request.Materials); err != nil {
		return nil, err
	}
	if err := s.consumeEquipment(ctx, tx, writer, character.AccountID, receipt, request.Sources); err != nil {
		return nil, err
	}
	item.Level, progress.Experience = upgrade.Progress.Level, upgrade.Progress.Experience
	progress.InvestedExperience += upgrade.Experience
	if len(upgrade.Change) > 0 {
		delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "growth-change", receipt, nil, upgrade.Change)
		return &delivery, err
	}
	return nil, nil
}

func (s *Service) breakEquipmentLimit(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, item assets.Equipment,
	progress *equipment.State, spec equipment.Spec) error {
	if item.Category != assets.LightCone {
		return postgres.ErrInvalid
	}
	if err := s.checkGrowthBreakthrough(ctx, tx, character.AccountID, progress.Levels(item)); err != nil {
		return err
	}
	stage := progress.Breakthrough
	if _, err := spendGrowthBundle(ctx, tx, character, receipt, s.growth.equipmentPrices(spec).BreakthroughGold[stage], spec.Breakthroughs[stage]); err != nil {
		return err
	}
	progress.Breakthrough++
	return nil
}

func (s *Service) refineEquipment(ctx context.Context, tx *sql.Tx, writer assets.Writer, character characters.Profile, receipt string,
	request growthRequest, item assets.Equipment, progress *equipment.State, spec equipment.Spec) error {
	if item.Category != assets.LightCone || len(request.Sources) != 1 {
		return postgres.ErrInvalid
	}
	if progress.Refinement == equipment.MaxRefinement {
		return errEquipmentRefinement
	}
	source, err := equipmentMaterial(ctx, writer, item, request.Sources[0])
	if err != nil {
		return err
	}
	if source.Item != item.Item {
		return postgres.ErrInvalid
	}
	state, err := equipment.Decode(source, spec)
	if err != nil {
		return err
	}
	next := min(equipment.MaxRefinement, progress.Refinement+1+state.Refinement)
	var gold int64
	for _, rank := range spec.Refinement[progress.Refinement:next] {
		gold += rank.Gold
	}
	if _, err := spendGrowthBundle(ctx, tx, character, receipt, gold, nil); err != nil {
		return err
	}
	if err := s.consumeEquipment(ctx, tx, writer, character.AccountID, receipt, request.Sources); err != nil {
		return err
	}
	progress.Refinement = next
	return nil
}

func equipmentMaterial(ctx context.Context, writer assets.Writer, target assets.Equipment, id string) (assets.Equipment, error) {
	if target.ID == id {
		return assets.Equipment{}, postgres.ErrInvalid
	}
	source, err := writer.Equipment(ctx, id)
	if err != nil {
		return assets.Equipment{}, err
	}
	if source.Locked {
		return assets.Equipment{}, backpack.ErrEquipmentLocked
	}
	if source.Category != target.Category {
		return assets.Equipment{}, postgres.ErrInvalid
	}
	return source, nil
}

func (s *Service) consumeEquipment(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, receipt string, ids []string) error {
	for i, id := range ids {
		if _, err := writer.DestroyEquipment(ctx, id, growthReceipt(receipt, i)); err != nil {
			return backpack.HTTPError(err)
		}
	}
	return releaseEquipment(ctx, tx, account, ids, "")
}

func (s *Service) destroyEquipmentInstance(ctx context.Context, tx *sql.Tx, writer assets.Writer, account, instance, receipt string) error {
	destroyed, err := writer.DestroyEquipment(ctx, instance, receipt)
	if err != nil || !destroyed {
		return backpack.HTTPError(err)
	}
	if err := releaseEquipment(ctx, tx, account, []string{instance}, ""); err != nil {
		return err
	}
	return s.clampSavedGearHealth(ctx, tx, account)
}

func releaseEquipment(ctx context.Context, tx *sql.Tx, account string, instances []string, except string) error {
	if len(instances) == 0 {
		return nil
	}
	ids, err := characters.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if id == except {
			continue
		}
		character, err := characters.ReadOwned(ctx, tx, account, id)
		if err != nil {
			return err
		}
		saved, err := roles.Read(character)
		if err != nil {
			return err
		}
		before := len(saved.Growth.Equipment)
		for slot, instance := range saved.Growth.Equipment {
			if slices.Contains(instances, instance) {
				delete(saved.Growth.Equipment, slot)
			}
		}
		if len(saved.Growth.Equipment) != before {
			if _, err := roles.WriteGrowthTx(ctx, tx, character, saved.Growth); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) clampSavedGearHealth(ctx context.Context, tx *sql.Tx, account string) error {
	rows, err := tx.QueryContext(ctx, `SELECT c.id,v.health FROM characters c JOIN player_character_vitals v ON v.character_id=c.id
		WHERE c.account_id=$1 AND v.health>0 ORDER BY c.id`, account)
	if err != nil {
		return err
	}
	health := make(map[string]int32)
	for rows.Next() {
		var id string
		var value int32
		if err := rows.Scan(&id, &value); err != nil {
			rows.Close()
			return err
		}
		health[id] = value
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, id := range slices.Sorted(maps.Keys(health)) {
		member, err := s.ownedFormationProfile(ctx, tx, account, id)
		if err != nil {
			return err
		}
		maximum := *member.Profile.Attributes.MaxHealth
		if health[id] > maximum {
			if err := combat.WriteHealthTx(ctx, tx, account, id, maximum); err != nil {
				return err
			}
		}
	}
	return nil
}
