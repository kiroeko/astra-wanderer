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
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

var errGrowthMaterial = &backend.HTTPError{Status: http.StatusConflict, Code: "growth_material_missing", Message: "not enough confirmed materials"}
var errMaxRefinement = &backend.HTTPError{Status: http.StatusConflict, Code: "growth_refinement_max", Message: "character refinement is already at its maximum"}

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
	CharacterID  string              `json:"character_id"`
	Level        int                 `json:"level"`
	Experience   int64               `json:"experience"`
	Refinement   int                 `json:"refinement"`
	Equipment    []growthGear        `json:"equipment"`
	Options      []growthGearOption  `json:"options"`
	Stats        growthStats         `json:"stats"`
	ChargedBow   bool                `json:"charged_bow"`
	Acquisitions []growthAcquisition `json:"acquisitions"`
}

type growthRequest struct {
	Character string `json:"character"`
	Operation string `json:"operation"`
	Slot      string `json:"slot,omitempty"`
	Item      string `json:"item,omitempty"`
	Template  string `json:"template,omitempty"`
}

type acquisitionReceipt struct {
	CharacterID string `json:"character_id"`
	Template    string `json:"template"`
	Refinement  int    `json:"refinement"`
	Created     bool   `json:"created"`
}

func (s *Service) RegisterGrowthRoutes(a *backend.API) {
	const path = "/v1/characters/{character}/growth"
	a.Protect("GET "+path, func(w http.ResponseWriter, r *http.Request, caller backend.Identity) error {
		view, err := s.characterGrowth(r.Context(), caller.ID, r.PathValue("character"))
		return backend.Respond(w, view, err)
	})
	a.Protect("POST "+path+"/equipment", func(w http.ResponseWriter, r *http.Request, caller backend.Identity) error {
		var input struct{ Slot, Item string }
		if err := backend.ReadJSON(w, r, &input); err != nil || !backend.ValidKey(input.Slot, 32) ||
			input.Item != "" && !backend.ValidKey(input.Item, 64) {
			return backend.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "equipment", Slot: input.Slot, Item: input.Item,
		})
		return backend.Respond(w, result, err)
	})
	a.Protect("POST "+path+"/acquire", func(w http.ResponseWriter, r *http.Request, caller backend.Identity) error {
		var input struct{ Template string }
		if err := backend.ReadJSON(w, r, &input); err != nil || !backend.ValidKey(input.Template, 64) {
			return backend.ErrInvalid
		}
		result, err := s.mutateGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), growthRequest{
			Character: r.PathValue("character"), Operation: "acquire", Template: input.Template,
		})
		return backend.Respond(w, result, err)
	})
}

func (s *Service) characterGrowth(ctx context.Context, account, id string) (growthView, error) {
	if !backend.ValidKey(id, 64) {
		return growthView{}, backend.ErrInvalid
	}
	tx, err := s.Store.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return growthView{}, err
	}
	defer tx.Rollback()
	character, err := backend.ScanCharacter(tx.QueryRowContext(ctx, `SELECT `+backend.CharacterColumns+` FROM characters WHERE account_id = $1 AND id = $2`, account, id))
	if err != nil {
		return growthView{}, err
	}
	view, err := s.growthView(ctx, tx, character)
	if err != nil {
		return growthView{}, err
	}
	return view, tx.Commit()
}

func (s *Service) growthView(ctx context.Context, tx *sql.Tx, character backend.Character) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	profile := s.Growth.profile(character, saved)
	view := growthView{CharacterID: character.ID, Level: CharacterLevel(character), Experience: saved.Experience, Refinement: saved.Growth.Refinement,
		Equipment: make([]growthGear, 0), Options: make([]growthGearOption, 0, len(s.Growth.Equipment)),
		Acquisitions: make([]growthAcquisition, 0, len(s.Growth.Acquisitions)),
		ChargedBow:   slices.Contains(s.ProjectileActions[character.Template], exploration.ChargedArrowAction),
		Stats: growthStats{MaxHealth: withDefault(profile.Attributes.MaxHealth, 200), AttackDamage: withDefault(profile.Attributes.Damage, 10),
			AttackRange: withDefault(profile.Attributes.Range, 1000), MoveSpeed: withDefault(profile.Attributes.MoveSpeed, 80), RangedDamageBonus: profile.RangedDamageBonus}}
	materials, err := growthMaterials(ctx, tx, character.ID)
	if err != nil {
		return growthView{}, err
	}
	for _, spec := range s.Growth.Equipment {
		owned := saved.Growth.Owned[spec.Key]
		view.Options = append(view.Options, growthGearOption{Slot: spec.Slot, Item: spec.Key, Name: spec.Name,
			Material: spec.Cost.Key, Quantity: spec.Cost.Quantity, Owned: owned.ID != "",
			Available: owned.ID != "" || materials[spec.Cost.Key] >= spec.Cost.Quantity})
		if owned.ID != "" && saved.Growth.Equipped[spec.Slot] == spec.Key {
			view.Equipment = append(view.Equipment, growthGear{Slot: spec.Slot, Item: spec.Key, Name: spec.Name, InstanceID: owned.ID})
		}
	}
	for _, spec := range s.Growth.Acquisitions {
		owned, err := findGrowthCharacter(ctx, tx, character.AccountID, spec.Template.Key, false)
		if err != nil && err != backend.ErrNotFound {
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
		view.Acquisitions = append(view.Acquisitions, growthAcquisition{Template: spec.Template.Key, Name: spec.Template.Name,
			Material: spec.Cost.Key, Quantity: spec.Cost.Quantity, Owned: owned.ID != "", Refinement: refinement,
			Available: refinement < maxRefinement && materials[spec.Cost.Key] >= spec.Cost.Quantity})
	}
	return view, nil
}

func growthMaterials(ctx context.Context, tx *sql.Tx, character string) (map[string]int64, error) {
	rows, err := tx.QueryContext(ctx, `SELECT item_key, quantity FROM item_stacks WHERE character_id = $1 AND quantity > 0`, character)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	materials := make(map[string]int64)
	for rows.Next() {
		var key string
		var quantity int64
		if err := rows.Scan(&key, &quantity); err != nil {
			return nil, err
		}
		materials[key] = quantity
	}
	return materials, rows.Err()
}

func (s *Service) mutateGrowth(ctx context.Context, account, key string, request growthRequest) (json.RawMessage, error) {
	if !backend.ValidKey(key, 96) || !backend.ValidKey(request.Character, 64) {
		return nil, backend.ErrInvalid
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	return backend.InTx(ctx, s.Store, func(tx *sql.Tx) (json.RawMessage, error) {
		var locked string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NULL FOR UPDATE`, account).Scan(&locked); err != nil {
			if backend.IsMissing(err) {
				return nil, backend.ErrNotFound
			}
			return nil, err
		}
		var replay json.RawMessage
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT request_data = $3::jsonb, response_data FROM character_growth_actions WHERE account_id = $1 AND request_id = $2`,
			account, key, string(encoded)).Scan(&same, &replay)
		if !backend.IsMissing(err) {
			if err == nil && !same {
				return nil, backend.ErrConflict
			}
			return replay, err
		}
		character, err := backend.ScanCharacter(tx.QueryRowContext(ctx, `SELECT `+backend.CharacterColumns+` FROM characters WHERE account_id = $1 AND id = $2 FOR UPDATE`,
			account, request.Character))
		if err != nil {
			return nil, err
		}
		var result any
		switch request.Operation {
		case "equipment":
			result, err = s.equipGrowth(ctx, tx, character, key, request.Slot, request.Item)
		case "acquire":
			result, err = s.acquireGrowth(ctx, tx, character, key, request.Template)
		default:
			return nil, backend.ErrInvalid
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

func (s *Service) equipGrowth(ctx context.Context, tx *sql.Tx, character backend.Character, request, slot, item string) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	growth := saved.Growth
	if item == "" {
		if !slices.ContainsFunc(s.Growth.Equipment, func(spec EquipmentSpec) bool { return spec.Slot == slot }) && growth.Equipped[slot] == "" {
			return growthView{}, backend.ErrInvalid
		}
		delete(growth.Equipped, slot)
	} else {
		spec, found := s.Growth.equipment(item)
		if !found || spec.Slot != slot {
			return growthView{}, backend.ErrInvalid
		}
		if growth.Owned[item].ID == "" {
			if err := spendGrowthMaterial(ctx, tx, character.ID, request, spec.Cost); err != nil {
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

func (s *Service) acquireGrowth(ctx context.Context, tx *sql.Tx, source backend.Character, request, template string) (acquisitionReceipt, error) {
	index := slices.IndexFunc(s.Growth.Acquisitions, func(spec AcquisitionSpec) bool { return spec.Template.Key == template })
	if index < 0 {
		return acquisitionReceipt{}, backend.ErrInvalid
	}
	spec := s.Growth.Acquisitions[index]
	target, err := findGrowthCharacter(ctx, tx, source.AccountID, template, true)
	if err != nil && err != backend.ErrNotFound {
		return acquisitionReceipt{}, err
	}
	created := target.ID == ""
	if err := spendGrowthMaterial(ctx, tx, source.ID, request, spec.Cost); err != nil {
		return acquisitionReceipt{}, err
	}
	if created {
		name := []rune(spec.Template.Name)
		if len(name) > 24 {
			name = name[:24]
		}
		target, err = backend.CreateCharacterInTx(ctx, tx, source.AccountID, string(name)+"-"+rand.Text()[:6], template, spec.Template.Initial)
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

func findGrowthCharacter(ctx context.Context, tx *sql.Tx, account, template string, lock bool) (backend.Character, error) {
	query := `SELECT ` + backend.CharacterColumns + ` FROM characters WHERE account_id = $1 AND template_key = $2 ORDER BY created_at, id LIMIT 1`
	if lock {
		query += ` FOR UPDATE`
	}
	return backend.ScanCharacter(tx.QueryRowContext(ctx, query, account, template))
}

func spendGrowthMaterial(ctx context.Context, tx *sql.Tx, character, receipt string, cost backend.ItemStack) error {
	var remaining int64
	err := tx.QueryRowContext(ctx, `UPDATE item_stacks SET quantity = quantity - $3 WHERE character_id = $1 AND item_key = $2 AND quantity >= $3 RETURNING quantity`,
		character, cost.Key, cost.Quantity).Scan(&remaining)
	if backend.IsMissing(err) {
		return errGrowthMaterial
	}
	if err != nil {
		return err
	}
	return assets.RecordItemChange(ctx, tx, character, "growth", receipt, backend.ItemStack{Key: cost.Key, Quantity: -cost.Quantity})
}

func writeGrowthSave(ctx context.Context, tx *sql.Tx, character backend.Character, growth characterGrowth) (backend.Character, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return backend.Character{}, err
	}
	encoded, err := json.Marshal(growth)
	if err != nil {
		return backend.Character{}, err
	}
	document["growth"] = encoded
	data, err := json.Marshal(document)
	if err != nil {
		return backend.Character{}, err
	}
	save, err := backend.EncodeSave(data)
	if err != nil {
		return backend.Character{}, fmt.Errorf("encode growth save: %w", err)
	}
	return backend.ScanCharacter(tx.QueryRowContext(ctx, `UPDATE characters SET save_data = $2::jsonb, save_version = save_version + 1 WHERE id = $1 RETURNING `+backend.CharacterColumns,
		character.ID, string(save)))
}
