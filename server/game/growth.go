package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

var errGrowthMaterial = &httpapi.HTTPError{Status: http.StatusConflict, Code: "growth_material_missing", Message: "not enough confirmed materials"}
var errMaxRefinement = &httpapi.HTTPError{Status: http.StatusConflict, Code: "growth_refinement_max", Message: "character refinement is already at its maximum"}
var errMaxCharacterLevel = &httpapi.HTTPError{Status: http.StatusConflict, Code: "character_level_max", Message: "character level is already at its maximum"}

type growthStats struct {
	MaxHealth         int32 `json:"max_health"`
	AttackDamage      int32 `json:"attack_damage"`
	AttackRange       int32 `json:"attack_range"`
	MoveSpeed         int32 `json:"move_units_per_tick"`
	RangedDamageBonus int32 `json:"ranged_damage_bonus"`
}

type growthGear struct {
	Slot       string `json:"slot"`
	Item       string `json:"item"`
	Name       string `json:"name"`
	InstanceID string `json:"instance_id"`
	Level      int    `json:"level"`
}

type growthGearOption struct {
	Slot       string             `json:"slot"`
	Item       string             `json:"item"`
	Name       string             `json:"name"`
	Material   string             `json:"material"`
	Quantity   int64              `json:"quantity"`
	Owned      bool               `json:"owned"`
	Available  bool               `json:"available"`
	InstanceID string             `json:"instance_id,omitempty"`
	Level      int                `json:"level"`
	Upgrade    *growthGearUpgrade `json:"upgrade,omitempty"`
}

type growthGearUpgrade struct {
	Material  string `json:"material"`
	Quantity  int64  `json:"quantity"`
	Available bool   `json:"available"`
}

type growthPreset struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type growthAcquisition struct {
	Template       string `json:"template"`
	Name           string `json:"name"`
	Material       string `json:"material"`
	Quantity       int64  `json:"quantity"`
	CopiesReceived int64  `json:"copies_received"`
	Available      bool   `json:"available"`
}

type growthConstellation struct {
	Material  string `json:"material"`
	Quantity  int64  `json:"quantity"`
	Available bool   `json:"available"`
}

type characterDetails struct {
	CharacterID       string        `json:"character_id"`
	Name              string        `json:"name"`
	Template          string        `json:"template"`
	Level             int           `json:"level"`
	Experience        int64         `json:"experience"`
	Refinement        int           `json:"refinement"`
	Favor             int64         `json:"favor"`
	ControlledSeconds int64         `json:"controlled_seconds"`
	CopiesReceived    int64         `json:"copies_received"`
	Skills            []growthSkill `json:"skills"`
	Equipment         []growthGear  `json:"equipment"`
	Stats             growthStats   `json:"stats"`
	ChargedBow        bool          `json:"charged_bow"`
}

type growthView struct {
	characterDetails
	Constellation       *growthConstellation `json:"constellation,omitempty"`
	EquipmentPreset     string               `json:"equipment_preset"`
	EquipmentPresets    []growthPreset       `json:"equipment_presets"`
	Options             []growthGearOption   `json:"options"`
	Acquisitions        []growthAcquisition  `json:"acquisitions"`
	ExperienceMaterials []growthMaterial     `json:"experience_materials"`
}

type growthMaterial struct {
	ExperienceMaterialSpec
	Quantity int64 `json:"quantity"`
}

type growthRequest struct {
	Character string `json:"character"`
	Operation string `json:"operation"`
	Slot      string `json:"slot,omitempty"`
	Item      string `json:"item,omitempty"`
	Template  string `json:"template,omitempty"`
	Preset    string `json:"equipment_preset,omitempty"`
	Name      string `json:"name,omitempty"`
	Skill     string `json:"skill,omitempty"`
	Quantity  int64  `json:"quantity,omitempty"`
}

func (s *Service) RegisterGrowthRoutes(a PlayerRoutes) {
	const path = "/v1/characters/{character}/growth"
	a.Protect("GET "+path, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		view, err := s.characterGrowth(r.Context(), caller.ID, r.PathValue("character"), r.URL.Query().Get("equipment_preset"))
		return httpjson.OK(w, view, err)
	})
	a.Protect("POST "+path+"/equipment", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Slot   string `json:"slot"`
			Item   string `json:"item"`
			Preset string `json:"equipment_preset"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Slot, 32) ||
			input.Item != "" && !keys.Valid(input.Item, 64) || input.Preset != "" && !keys.Valid(input.Preset, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "equipment", Slot: input.Slot, Item: input.Item, Preset: input.Preset,
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/acquire", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct{ Template string }
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Template, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "acquire", Template: input.Template,
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/constellation", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "constellation",
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/experience", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Item     string `json:"item"`
			Quantity int64  `json:"quantity"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !validGrowthCost(assets.ItemStack{Key: input.Item, Quantity: input.Quantity}) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "experience", Item: input.Item, Quantity: input.Quantity,
		})
		return httpjson.OK(w, result, err)
	})
	s.registerEquipmentManagementRoutes(a, path)
	a.Protect("POST "+path+"/skills/{skill}/upgrade", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		skill := r.PathValue("skill")
		if !keys.Valid(skill, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "skill", Skill: skill,
		})
		return httpjson.OK(w, result, err)
	})
}

func (s *Service) characterGrowth(ctx context.Context, account, id, preset string) (growthView, error) {
	if !keys.Valid(id, 64) || preset != "" && !keys.Valid(preset, 64) {
		return growthView{}, postgres.ErrInvalid
	}
	tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return growthView{}, err
	}
	defer tx.Rollback()
	character, err := characters.ReadOwned(ctx, tx, account, id)
	if err != nil {
		return growthView{}, err
	}
	view, err := s.growthView(ctx, tx, character, preset)
	if err != nil {
		return growthView{}, err
	}
	return view, tx.Commit()
}

func (s *Service) growthView(ctx context.Context, tx *sql.Tx, character characters.Profile, selected string) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	selected, preset, err := resolveEquipmentPreset(saved.Growth, selected)
	if err != nil {
		return growthView{}, err
	}
	detail, err := s.describeCharacter(ctx, tx, character, saved, preset)
	if err != nil {
		return growthView{}, err
	}
	defaultPreset, _ := saved.Growth.equipmentPreset(defaultEquipmentPreset)
	presets := []growthPreset{{Key: defaultEquipmentPreset, Name: defaultPreset.Name}}
	for _, key := range slices.Sorted(maps.Keys(saved.Growth.Presets)) {
		if key != defaultEquipmentPreset {
			presets = append(presets, growthPreset{Key: key, Name: saved.Growth.Presets[key].Name})
		}
	}
	template, _ := s.templates.lookup(character.Template)
	view := growthView{characterDetails: detail, EquipmentPreset: selected, EquipmentPresets: presets,
		Options:             make([]growthGearOption, 0, len(s.growth.Equipment)),
		Acquisitions:        make([]growthAcquisition, 0, len(s.templates.entries)),
		ExperienceMaterials: make([]growthMaterial, 0, len(s.growth.ExperienceMaterials))}
	backpack, err := playerBackpack(ctx, tx, character)
	if err != nil {
		return growthView{}, err
	}
	stacks, err := assets.ReadItems(ctx, tx, backpack)
	if err != nil {
		return growthView{}, err
	}
	materials := make(map[string]int64, len(stacks))
	for _, stack := range stacks {
		materials[stack.Key] = stack.Quantity
	}
	if material := template.ConstellationMaterial; material != "" {
		quantity := materials[material]
		view.Constellation = &growthConstellation{Material: material, Quantity: quantity, Available: quantity > 0 &&
			saved.Growth.Refinement < maxRefinement && int64(saved.Growth.Refinement) < saved.Growth.DuplicateAcquisitions}
	}
	for _, material := range s.growth.ExperienceMaterials {
		view.ExperienceMaterials = append(view.ExperienceMaterials, growthMaterial{ExperienceMaterialSpec: material, Quantity: materials[material.Key]})
	}
	s.growth.projectEquipmentOptions(&view, saved.Growth, materials)
	view.Skills = template.skillGrowthView(saved.Growth, materials)
	for _, spec := range s.templates.entries {
		if spec.UnlockCost == nil {
			continue
		}
		owned, err := characters.FirstOfTemplate(ctx, tx, character.AccountID, spec.Key)
		if err != nil && err != postgres.ErrNotFound {
			return growthView{}, err
		}
		var copies int64
		if owned.ID != "" {
			ownedSave, err := readGrowthSave(owned)
			if err != nil {
				return growthView{}, err
			}
			copies = ownedSave.Growth.copiesReceived()
		}
		view.Acquisitions = append(view.Acquisitions, growthAcquisition{Template: spec.Key, Name: spec.Name,
			Material: spec.UnlockCost.Key, Quantity: spec.UnlockCost.Quantity, CopiesReceived: copies,
			Available: materials[spec.UnlockCost.Key] >= spec.UnlockCost.Quantity})
	}
	return view, nil
}

func (s *Service) describeCharacter(ctx context.Context, db worldStateReader, character characters.Profile, saved growthSave,
	preset equipmentPreset) (characterDetails, error) {
	profile := s.growth.profile(saved, preset)
	template, _ := s.templates.lookup(character.Template)
	template.addSkillBonuses(&profile, saved.Growth)
	detail := characterDetails{CharacterID: character.ID, Name: character.Name, Template: character.Template,
		Level: saved.level(), Experience: saved.Experience, Refinement: saved.Growth.Refinement, CopiesReceived: saved.Growth.copiesReceived(),
		Skills: template.skillGrowthView(saved.Growth, nil), Equipment: s.growth.equippedItems(saved.Growth, preset),
		ChargedBow: slices.Contains(template.ProjectileActions, exploration.ChargedArrowAction),
		Stats: growthStats{MaxHealth: *profile.Attributes.MaxHealth, AttackDamage: *profile.Attributes.Damage,
			AttackRange: *profile.Attributes.Range, MoveSpeed: *profile.Attributes.MoveSpeed, RangedDamageBonus: profile.RangedDamageBonus}}
	var controlledMicros int64
	if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT control_micros FROM player_character_bonds WHERE character_id=$1),0)`,
		character.ID).Scan(&controlledMicros); err != nil {
		return characterDetails{}, err
	}
	detail.ControlledSeconds = controlledMicros / microsPerSecond
	detail.Favor = detail.ControlledSeconds / s.growth.FavorSecondsPerPoint
	return detail, nil
}

func (s *Service) mutateGrowth(ctx context.Context, account, key string, request growthRequest) (json.RawMessage, error) {
	if !keys.Valid(key, 96) || !keys.Valid(request.Character, 64) {
		return nil, postgres.ErrInvalid
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (json.RawMessage, error) {
		if err := identity.LockAccountForUpdate(ctx, tx, account); err != nil {
			if postgres.IsMissing(err) {
				return nil, postgres.ErrNotFound
			}
			return nil, err
		}
		var replay json.RawMessage
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT request_data = $3::jsonb, response_data FROM character_growth_actions WHERE account_id = $1 AND request_id = $2`,
			account, key, string(encoded)).Scan(&same, &replay)
		if !postgres.IsMissing(err) {
			if err == nil && !same {
				return nil, postgres.ErrConflict
			}
			return replay, err
		}
		character, err := characters.LockOwned(ctx, tx, account, request.Character)
		if err != nil {
			return nil, err
		}
		var result any
		switch request.Operation {
		case "equipment":
			result, err = s.equipGrowth(ctx, tx, character, key, request)
		case "equipment-preset":
			result, err = s.createEquipmentPreset(ctx, tx, character, request.Name)
		case "equipment-destroy", "equipment-upgrade":
			result, err = s.changeOwnedEquipment(ctx, tx, character, key, request)
		case "acquire":
			result, err = s.acquireGrowth(ctx, tx, character, key, request.Template)
		case "constellation":
			result, err = s.increaseConstellation(ctx, tx, character, key)
		case "experience":
			result, err = s.applyExperienceMaterial(ctx, tx, character, key, assets.ItemStack{Key: request.Item, Quantity: request.Quantity})
		case "skill":
			result, err = s.upgradeCharacterSkill(ctx, tx, character, key, request.Skill)
		default:
			return nil, postgres.ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		response, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO character_growth_actions (account_id, request_id, request_data, response_data) VALUES ($1,$2,$3::jsonb,$4::jsonb)`,
			account, key, string(encoded), string(response))
		return response, err
	})
}

// Campaigns have a stable backpack attached to the protagonist's principal.
// The platform's standalone characters continue to own their item stacks.
func playerBackpack(ctx context.Context, tx *sql.Tx, character characters.Profile) (string, error) {
	var backpack string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT protagonist_id FROM player_saves WHERE account_id=$1),$2::varchar)`,
		character.AccountID, character.ID).Scan(&backpack)
	return backpack, err
}

func spendGrowthMaterial(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, cost assets.ItemStack) (assets.Writer, error) {
	backpack, err := playerBackpack(ctx, tx, character)
	if err != nil {
		return assets.Writer{}, err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, backpack)
	if err != nil {
		return assets.Writer{}, err
	}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "growth", receipt, nil, cost)
	if err != nil {
		return assets.Writer{}, err
	}
	if !spent {
		return assets.Writer{}, errGrowthMaterial
	}
	return writer, nil
}

func (s *Service) applyExperienceMaterial(ctx context.Context, tx *sql.Tx, character characters.Profile, request string, cost assets.ItemStack) (growthView, error) {
	index := slices.IndexFunc(s.growth.ExperienceMaterials, func(material ExperienceMaterialSpec) bool { return material.Key == cost.Key })
	if index < 0 || !validGrowthCost(cost) {
		return growthView{}, postgres.ErrInvalid
	}
	progress, err := readProgress(character)
	if err != nil {
		return growthView{}, err
	}
	if progress.Level >= 10_000 {
		return growthView{}, errMaxCharacterLevel
	}
	if _, err := spendGrowthMaterial(ctx, tx, character, request, cost); err != nil {
		return growthView{}, err
	}
	total := min(xpLimit, progress.Experience+cost.Quantity*s.growth.ExperienceMaterials[index].Experience)
	level := min(10_000, progress.Level+int(total/xpPerLevel-progress.Experience/xpPerLevel))
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return growthView{}, err
	}
	document["level"] = json.RawMessage(fmt.Sprint(level))
	document["experience"] = json.RawMessage(fmt.Sprint(total))
	data, err := json.Marshal(document)
	if err != nil {
		return growthView{}, err
	}
	updated, err := characters.SaveLocked(ctx, tx, character.ID, data)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated, "")
}

func writeGrowthSave(ctx context.Context, tx *sql.Tx, character characters.Profile, growth characterGrowth) (characters.Profile, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return characters.Profile{}, err
	}
	encoded, err := json.Marshal(growth)
	if err != nil {
		return characters.Profile{}, err
	}
	document["growth"] = encoded
	data, err := json.Marshal(document)
	if err != nil {
		return characters.Profile{}, err
	}
	updated, err := characters.SaveLocked(ctx, tx, character.ID, data)
	if err == postgres.ErrInvalid {
		return characters.Profile{}, fmt.Errorf("encode growth save: %w", err)
	}
	return updated, err
}
