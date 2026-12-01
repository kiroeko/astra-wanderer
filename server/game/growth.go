package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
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
}

type growthGearOption struct {
	Slot      string `json:"slot"`
	Item      string `json:"item"`
	Name      string `json:"name"`
	Material  string `json:"material"`
	Quantity  int64  `json:"quantity"`
	Owned     bool   `json:"owned"`
	Available bool   `json:"available"`
}

type growthAcquisition struct {
	Template   string `json:"template"`
	Name       string `json:"name"`
	Material   string `json:"material"`
	Quantity   int64  `json:"quantity"`
	Owned      bool   `json:"owned"`
	Refinement int    `json:"refinement"`
	Available  bool   `json:"available"`
}

type growthView struct {
	CharacterID         string              `json:"character_id"`
	Level               int                 `json:"level"`
	Experience          int64               `json:"experience"`
	Refinement          int                 `json:"refinement"`
	Equipment           []growthGear        `json:"equipment"`
	Options             []growthGearOption  `json:"options"`
	Stats               growthStats         `json:"stats"`
	ChargedBow          bool                `json:"charged_bow"`
	Acquisitions        []growthAcquisition `json:"acquisitions"`
	ExperienceMaterials []growthMaterial    `json:"experience_materials"`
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
	Quantity  int64  `json:"quantity,omitempty"`
}

type acquisitionReceipt struct {
	CharacterID string `json:"character_id"`
	Template    string `json:"template"`
	Refinement  int    `json:"refinement"`
	Created     bool   `json:"created"`
}

func (s *Service) RegisterGrowthRoutes(a PlayerRoutes) {
	const path = "/v1/characters/{character}/growth"
	a.Protect("GET "+path, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		view, err := s.characterGrowth(r.Context(), caller.ID, r.PathValue("character"))
		return httpjson.OK(w, view, err)
	})
	a.Protect("POST "+path+"/equipment", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct{ Slot, Item string }
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Slot, 32) ||
			input.Item != "" && !keys.Valid(input.Item, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "equipment", Slot: input.Slot, Item: input.Item,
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
}

func (s *Service) characterGrowth(ctx context.Context, account, id string) (growthView, error) {
	if !keys.Valid(id, 64) {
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
	view, err := s.growthView(ctx, tx, character)
	if err != nil {
		return growthView{}, err
	}
	return view, tx.Commit()
}

func (s *Service) growthView(ctx context.Context, tx *sql.Tx, character characters.Profile) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	profile := s.growth.profile(saved)
	template, _ := s.templates.lookup(character.Template)
	view := growthView{CharacterID: character.ID, Level: saved.level(), Experience: saved.Experience, Refinement: saved.Growth.Refinement,
		Equipment: make([]growthGear, 0), Options: make([]growthGearOption, 0, len(s.growth.Equipment)),
		Acquisitions:        make([]growthAcquisition, 0, len(s.templates.entries)),
		ExperienceMaterials: make([]growthMaterial, 0, len(s.growth.ExperienceMaterials)),
		ChargedBow:          slices.Contains(template.ProjectileActions, exploration.ChargedArrowAction),
		Stats: growthStats{MaxHealth: *profile.Attributes.MaxHealth, AttackDamage: *profile.Attributes.Damage,
			AttackRange: *profile.Attributes.Range, MoveSpeed: *profile.Attributes.MoveSpeed, RangedDamageBonus: profile.RangedDamageBonus}}
	backpack, err := growthBackpack(ctx, tx, character)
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
	for _, material := range s.growth.ExperienceMaterials {
		view.ExperienceMaterials = append(view.ExperienceMaterials, growthMaterial{ExperienceMaterialSpec: material, Quantity: materials[material.Key]})
	}
	for _, spec := range s.growth.Equipment {
		owned := saved.Growth.Owned[spec.Key]
		view.Options = append(view.Options, growthGearOption{Slot: spec.Slot, Item: spec.Key, Name: spec.Name,
			Material: spec.Cost.Key, Quantity: spec.Cost.Quantity, Owned: owned.ID != "",
			Available: owned.ID != "" || materials[spec.Cost.Key] >= spec.Cost.Quantity})
		if owned.ID != "" && saved.Growth.Equipped[spec.Slot] == spec.Key {
			view.Equipment = append(view.Equipment, growthGear{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, InstanceID: owned.ID})
		}
	}
	for _, spec := range s.templates.entries {
		if spec.UnlockCost == nil {
			continue
		}
		owned, err := characters.FirstOfTemplate(ctx, tx, character.AccountID, spec.Key)
		if err != nil && err != postgres.ErrNotFound {
			return growthView{}, err
		}
		var refinement int
		if owned.ID != "" {
			ownedSave, err := readGrowthSave(owned)
			if err != nil {
				return growthView{}, err
			}
			refinement = ownedSave.Growth.Refinement
		}
		view.Acquisitions = append(view.Acquisitions, growthAcquisition{Template: spec.Key, Name: spec.Name,
			Material: spec.UnlockCost.Key, Quantity: spec.UnlockCost.Quantity, Owned: owned.ID != "", Refinement: refinement,
			Available: refinement < maxRefinement && materials[spec.UnlockCost.Key] >= spec.UnlockCost.Quantity})
	}
	return view, nil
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
			result, err = s.equipGrowth(ctx, tx, character, key, request.Slot, request.Item)
		case "acquire":
			result, err = s.acquireGrowth(ctx, tx, character, key, request.Template)
		case "experience":
			result, err = s.applyExperienceMaterial(ctx, tx, character, key, assets.ItemStack{Key: request.Item, Quantity: request.Quantity})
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

func (s *Service) equipGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile, request, slot, item string) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	if item == "" {
		if !slices.ContainsFunc(s.growth.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == slot }) && growth.Equipped[slot] == "" {
			return growthView{}, postgres.ErrInvalid
		}
		delete(growth.Equipped, slot)
	} else {
		spec, found := s.growth.equipment(item)
		if !found || spec.Slot != slot {
			return growthView{}, postgres.ErrInvalid
		}
		if growth.Owned[item].ID == "" {
			if err := spendGrowthMaterial(ctx, tx, character, request, spec.Cost); err != nil {
				return growthView{}, err
			}
			if growth.Owned == nil {
				growth.Owned = make(map[string]equipmentInstance)
			}
			growth.Owned[item] = equipmentInstance{ID: rand.Text(), Item: spec.Key}
		}
		if growth.Equipped == nil {
			growth.Equipped = make(map[string]string)
		}
		growth.Equipped[slot] = item
	}
	updated, err := writeGrowthSave(ctx, tx, character, growth)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}

func (s *Service) acquireGrowth(ctx context.Context, tx *sql.Tx, source characters.Profile, request, template string) (acquisitionReceipt, error) {
	spec, found := s.templates.lookup(template)
	if !found || spec.UnlockCost == nil {
		return acquisitionReceipt{}, postgres.ErrInvalid
	}
	target, err := characters.LockFirstOfTemplate(ctx, tx, source.AccountID, template)
	if err != nil && err != postgres.ErrNotFound {
		return acquisitionReceipt{}, err
	}
	created := target.ID == ""
	if err := spendGrowthMaterial(ctx, tx, source, request, *spec.UnlockCost); err != nil {
		return acquisitionReceipt{}, err
	}
	if created {
		name := []rune(spec.Name)
		if len(name) > 24 {
			name = name[:24]
		}
		target, err = characters.Create(ctx, tx, source.AccountID, string(name)+"-"+rand.Text()[:6], template, spec.Initial)
		return acquisitionReceipt{CharacterID: target.ID, Template: template, Created: true}, err
	}
	saved, err := readGrowthSave(target)
	if err != nil {
		return acquisitionReceipt{}, err
	}
	if saved.Growth.Refinement >= maxRefinement {
		return acquisitionReceipt{}, errMaxRefinement
	}
	saved.Growth.Refinement++
	_, err = writeGrowthSave(ctx, tx, target, saved.Growth)
	return acquisitionReceipt{CharacterID: target.ID, Template: template, Refinement: saved.Growth.Refinement}, err
}

// Campaigns have a stable backpack attached to the protagonist's principal.
// The platform's standalone characters continue to own their item stacks.
func growthBackpack(ctx context.Context, tx *sql.Tx, character characters.Profile) (string, error) {
	var backpack string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT protagonist_id FROM player_saves WHERE account_id=$1),$2::varchar)`,
		character.AccountID, character.ID).Scan(&backpack)
	return backpack, err
}

func spendGrowthMaterial(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, cost assets.ItemStack) error {
	backpack, err := growthBackpack(ctx, tx, character)
	if err != nil {
		return err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, backpack)
	if err != nil {
		return err
	}
	spent, err := writer.Spend(ctx, assets.GoldCurrency, "growth", receipt, nil, cost)
	if err != nil {
		return err
	}
	if !spent {
		return errGrowthMaterial
	}
	return nil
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
	if err := spendGrowthMaterial(ctx, tx, character, request, cost); err != nil {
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
	return s.growthView(ctx, tx, updated)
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
