package game

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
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
var errNoLevelGain = &httpapi.HTTPError{Status: http.StatusConflict, Code: "growth_needs_one_level", Message: "select enough materials to gain at least one level"}
var errGrowthBreakthrough = &httpapi.HTTPError{Status: http.StatusConflict, Code: "growth_breakthrough_locked", Message: "reach the current level cap and required player level first"}
var errGrowthDefeated = &httpapi.HTTPError{Status: http.StatusConflict, Code: "growth_character_defeated", Message: "revive the character before leveling up or breaking through"}

type growthStats struct {
	MaxHealth         int32 `json:"max_health"`
	AttackDamage      int32 `json:"attack_damage"`
	AttackRange       int32 `json:"attack_range"`
	MoveSpeed         int32 `json:"move_units_per_tick"`
	RangedDamageBonus int32 `json:"ranged_damage_bonus"`
}

type growthGear struct {
	Slot       string          `json:"slot"`
	Item       string          `json:"item"`
	Name       string          `json:"name"`
	InstanceID string          `json:"instance_id"`
	Level      int             `json:"level"`
	LevelLimit int             `json:"level_limit"`
	Experience int64           `json:"experience"`
	Refinement int             `json:"refinement"`
	Locked     bool            `json:"locked"`
	Rarity     int             `json:"rarity,omitempty"`
	Path       string          `json:"path,omitempty"`
	Set        string          `json:"set,omitempty"`
	Main       []equippedAffix `json:"main_affixes,omitempty"`
	Sub        []equippedAffix `json:"sub_affixes,omitempty"`
}

type growthGearOption struct {
	Slot       string      `json:"slot"`
	Item       string      `json:"item"`
	Name       string      `json:"name"`
	Material   string      `json:"material"`
	Quantity   int64       `json:"quantity"`
	Owned      bool        `json:"owned"`
	Available  bool        `json:"available"`
	InstanceID string      `json:"instance_id,omitempty"`
	Level      int         `json:"level"`
	Equipment  *growthGear `json:"equipment,omitempty"`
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
	CharacterID      string               `json:"character_id"`
	Name             string               `json:"name"`
	Template         string               `json:"template"`
	Level            int                  `json:"level"`
	Experience       int64                `json:"experience"`
	LevelLimit       int                  `json:"level_limit"`
	Breakthrough     int                  `json:"breakthrough"`
	Refinement       int                  `json:"constellation_rank"`
	Rarity           int                  `json:"rarity"`
	Element          string               `json:"element"`
	Path             string               `json:"path"`
	WeaponAppearance string               `json:"weapon_appearance"`
	ExplorationSkill ExplorationSkillSpec `json:"exploration_skill"`
	Affinity         affinityView         `json:"affinity"`
	CopiesReceived   int64                `json:"copies_received"`
	Skills           []growthSkill        `json:"skills"`
	Equipment        []growthGear         `json:"equipment"`
	Stats            growthStats          `json:"stats"`
	ChargedBow       bool                 `json:"charged_bow"`
}

type growthView struct {
	characterDetails
	Constellation       *growthConstellation    `json:"constellation,omitempty"`
	Options             []growthGearOption      `json:"options"`
	Acquisitions        []growthAcquisition     `json:"acquisitions"`
	ExperienceMaterials []growthMaterial        `json:"experience_materials"`
	NextLevel           *LevelPrice             `json:"next_level,omitempty"`
	NextBreakthrough    *growthBreakthroughView `json:"next_breakthrough,omitempty"`
	Change              *assets.Delivery        `json:"change,omitempty"`
}

type growthBreakthroughView struct {
	Level       int                `json:"level"`
	PlayerLevel int                `json:"player_level"`
	Materials   []assets.ItemStack `json:"materials"`
	Gold        int64              `json:"gold"`
}

type growthMaterial struct {
	ExperienceMaterialSpec
	Quantity int64 `json:"quantity"`
}

type growthRequest struct {
	Character   string             `json:"character"`
	Operation   string             `json:"operation"`
	Slot        string             `json:"slot,omitempty"`
	Item        string             `json:"item,omitempty"`
	Template    string             `json:"template,omitempty"`
	Skill       string             `json:"skill,omitempty"`
	Materials   []assets.ItemStack `json:"materials,omitempty"`
	Sources     []string           `json:"sources,omitempty"`
	Locked      *bool              `json:"locked,omitempty"`
	DeviceScope string             `json:"device_scope,omitempty"`
}

func (s *Service) RegisterGrowthRoutes(a PlayerRoutes) {
	const path = "/v1/characters/{character}/growth"
	a.Protect("GET "+path, func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		view, err := s.characterGrowth(r.Context(), caller.ID, r.PathValue("character"))
		return httpjson.OK(w, view, err)
	})
	a.Protect("POST "+path+"/equipment", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Slot string `json:"slot"`
			Item string `json:"item"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Slot, 32) ||
			input.Item != "" && !keys.Valid(input.Item, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "equipment", Slot: input.Slot, Item: input.Item,
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/acquire", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct{ Template string }
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Template, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "acquire", Template: input.Template,
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/constellation", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "constellation",
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/experience", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		var input struct {
			Materials []assets.ItemStack `json:"materials"`
		}
		if err := httpjson.Read(w, r, &input); err != nil {
			return postgres.ErrInvalid
		}
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "experience", Materials: input.Materials,
		})
		return httpjson.OK(w, result, err)
	})
	a.Protect("POST "+path+"/breakthrough", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "breakthrough",
		})
		return httpjson.OK(w, result, err)
	})
	s.registerEquipmentManagementRoutes(a, path)
	a.Protect("POST "+path+"/skills/{skill}/upgrade", func(w http.ResponseWriter, r *http.Request, caller identity.Identity) error {
		skill := r.PathValue("skill")
		if !keys.Valid(skill, 64) {
			return postgres.ErrInvalid
		}
		result, err := s.mutatePlayerGrowth(r, caller, growthRequest{
			Character: r.PathValue("character"), Operation: "skill", Skill: skill,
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
	saved, err := readGrowthEquipment(ctx, tx, character, true)
	if err != nil {
		return growthView{}, err
	}
	detail, err := s.describeCharacter(ctx, tx, character, saved)
	if err != nil {
		return growthView{}, err
	}
	template, _ := s.templates.lookup(character.Template)
	view := growthView{characterDetails: detail,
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
	if err := s.growth.projectEquipmentOptions(&view, saved.Growth, template, materials); err != nil {
		return growthView{}, err
	}
	wallet, err := assets.ReadWallet(ctx, tx, backpack)
	if err != nil {
		return growthView{}, err
	}
	prices := s.growth.CharacterPrices[template.Rarity]
	progress := saved.progress()
	if progress.Level < progress.limit() {
		view.NextLevel = &prices.Levels[progress.Level-1]
	}
	if progress.Breakthrough < growthStages {
		view.NextBreakthrough = &growthBreakthroughView{Level: progress.limit(), PlayerLevel: s.growth.BreakthroughPlayerLevels[progress.Breakthrough],
			Materials: template.Breakthroughs[progress.Breakthrough], Gold: prices.BreakthroughGold[progress.Breakthrough]}
	}
	view.Skills = template.skillGrowthView(saved, materials, wallet[assets.GoldCurrency])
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

func (s *Service) describeCharacter(ctx context.Context, db worldStateReader, character characters.Profile, saved growthSave) (characterDetails, error) {
	template, _ := s.templates.lookup(character.Template)
	profile, err := s.growth.profile(saved, template)
	if err != nil {
		return characterDetails{}, err
	}
	equipment, err := s.growth.equippedItems(saved.Growth)
	if err != nil {
		return characterDetails{}, err
	}
	affinity, err := s.affinityView(ctx, db, template, character.ID)
	if err != nil {
		return characterDetails{}, err
	}
	detail := characterDetails{CharacterID: character.ID, Name: character.Name, Template: character.Template,
		Level: saved.level(), Experience: saved.Experience, Refinement: saved.Growth.Refinement, CopiesReceived: saved.Growth.copiesReceived(),
		Breakthrough: saved.Breakthrough, LevelLimit: saved.progress().limit(), Rarity: template.Rarity, Element: template.Element, Path: template.Path,
		WeaponAppearance: template.WeaponAppearance, ExplorationSkill: template.ExplorationSkill, Affinity: affinity,
		Skills: template.skillGrowthView(saved, nil, 0), Equipment: equipment,
		ChargedBow: slices.Contains(template.ProjectileActions, exploration.ChargedArrowAction),
		Stats: growthStats{MaxHealth: *profile.Attributes.MaxHealth, AttackDamage: *profile.Attributes.Damage,
			AttackRange: *profile.Attributes.Range, MoveSpeed: *profile.Attributes.MoveSpeed, RangedDamageBonus: profile.RangedDamageBonus}}
	return detail, nil
}

func (s *Service) mutateGrowth(ctx context.Context, account, key string, request growthRequest) (json.RawMessage, error) {
	return s.executeGrowth(ctx, account, key, request, growthAuthority{})
}

func (s *Service) mutatePlayerGrowth(r *http.Request, caller identity.Identity, request growthRequest) (json.RawMessage, error) {
	result, err := s.executeGrowth(r.Context(), caller.ID, r.Header.Get("Idempotency-Key"), request, growthAuthority{caller: &caller})
	return result, backpack.HTTPError(err)
}

func (s *Service) executeGrowth(ctx context.Context, account, key string, request growthRequest, authority growthAuthority) (json.RawMessage, error) {
	if !keys.Valid(key, 96) || !keys.Valid(request.Character, 64) {
		return nil, postgres.ErrInvalid
	}
	var err error
	request.Materials, err = normalizedCosts(request.Materials)
	if err != nil || len(request.Sources) > 32 {
		return nil, postgres.ErrInvalid
	}
	request.Sources = slices.Clone(request.Sources)
	slices.Sort(request.Sources)
	for i, id := range request.Sources {
		if !keys.Valid(id, 64) || i > 0 && request.Sources[i-1] == id {
			return nil, postgres.ErrInvalid
		}
	}
	request.DeviceScope = ""
	if request.Operation == "affinity-device" {
		if authority.seat == nil {
			return nil, postgres.ErrInvalid
		}
		member := authority.seat.Observation()
		request.DeviceScope = member.WorldID + "/" + member.Mode
	}
	encoded, err := json.Marshal(request)
	if err != nil {
		return nil, err
	}
	if authority.seat != nil {
		work, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
		defer cancel()
		ctx = work
	}
	var hold growthRoomHold
	var projection growthProjection
	response, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (json.RawMessage, error) {
		if err := identity.LockAccounts(ctx, tx, account); err != nil {
			if postgres.IsMissing(err) {
				return nil, postgres.ErrNotFound
			}
			return nil, err
		}
		if authority.caller != nil {
			if err := identity.LockGameSession(ctx, tx, *authority.caller); err != nil {
				return nil, err
			}
		}
		var replay json.RawMessage
		var same bool
		err := tx.QueryRowContext(ctx, `SELECT request_data = $3::jsonb, response_data FROM character_growth_actions WHERE account_id = $1 AND request_id = $2`,
			account, key, string(encoded)).Scan(&same, &replay)
		if !postgres.IsMissing(err) {
			if err == nil && !same {
				return nil, postgres.ErrConflict
			}
			if err == nil && authority.seat != nil && request.affectsCombat() {
				projection, err = readGrowthProjection(ctx, tx, authority.seat.Observation().ID, account)
			}
			return replay, err
		}
		if authority.seat != nil {
			if _, err := authority.seat.LockCharacter(ctx, tx); err != nil {
				return nil, err
			}
		}
		if request.affectsCombat() {
			if err := s.checkDungeonGrowth(ctx, tx, account, request, authority.seat); err != nil {
				return nil, err
			}
		}
		character, err := characters.LockOwned(ctx, tx, account, request.Character)
		if err != nil {
			return nil, err
		}
		if request.affectsCombat() {
			if authority.seat != nil {
				hold, err = s.beginGrowthHold(ctx, tx, authority.seat.Observation(), account, key)
				if err != nil {
					return nil, err
				}
			} else if s.HasFormationSeat != nil {
				active, err := s.HasFormationSeat(ctx, tx, account)
				if err != nil {
					return nil, err
				}
				if active {
					return nil, errGrowthRoom
				}
			}
		}
		var result any
		switch request.Operation {
		case "equipment":
			result, err = s.equipGrowth(ctx, tx, character, key, request)
		case "equipment-craft":
			result, err = s.craftGrowthEquipment(ctx, tx, character, key, request.Item)
		case "equipment-destroy":
			receipt := "growth/" + key
			if authority.inventoryReceipt != "" {
				// Both branches of inventory/destroy share one asset receipt key.
				receipt = authority.inventoryReceipt
			}
			result, err = s.changeOwnedEquipment(ctx, tx, character, receipt, request)
		case "equipment-upgrade", "equipment-breakthrough", "equipment-refine", "equipment-lock":
			result, err = s.changeOwnedEquipment(ctx, tx, character, key, request)
		case "acquire":
			result, err = s.acquireGrowth(ctx, tx, character, key, request.Template)
		case "affinity-device":
			result, err = s.useAffinityDevice(ctx, tx, character, authority.seat.Observation(), request.Item, key)
		case "constellation":
			result, err = s.increaseConstellation(ctx, tx, character, key)
		case "experience":
			result, err = s.applyExperienceMaterials(ctx, tx, character, key, request.Materials)
		case "breakthrough":
			result, err = s.breakCharacterLimit(ctx, tx, character, key)
		case "skill":
			result, err = s.upgradeCharacterSkill(ctx, tx, character, key, request.Skill)
		default:
			return nil, postgres.ErrInvalid
		}
		if err != nil {
			return nil, err
		}
		switch request.Operation {
		case "equipment", "equipment-upgrade", "equipment-refine":
			if err := s.clampSavedGearHealth(ctx, tx, account); err != nil {
				return nil, err
			}
		}
		if hold.room != "" {
			projection, err = s.stageGrowthProjection(ctx, tx, account, hold, request)
			if err != nil {
				return nil, err
			}
		}
		response, err := json.Marshal(result)
		if err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO character_growth_actions (account_id, request_id, request_data, response_data) VALUES ($1,$2,$3::jsonb,$4::jsonb)`,
			account, key, string(encoded), string(response))
		return response, err
	})
	if err != nil {
		s.releaseGrowthHold(ctx, hold)
		return nil, err
	}
	if projection.revision != 0 {
		apply, cancel := context.WithTimeout(context.WithoutCancel(ctx), 1500*time.Millisecond)
		defer cancel()
		if err := s.applyGrowthProjection(apply, projection); err != nil {
			return nil, errGrowthPublication
		}
	}
	return response, nil
}

// Campaigns have a stable backpack attached to the protagonist's principal.
// The platform's standalone characters continue to own their item stacks.
func playerBackpack(ctx context.Context, tx *sql.Tx, character characters.Profile) (string, error) {
	backpack, _, err := assets.InventoryOwner(ctx, tx, character.ID)
	return backpack, err
}

func spendGrowthMaterial(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, cost assets.ItemStack) (assets.Writer, error) {
	return spendGrowthBundle(ctx, tx, character, receipt, 0, []assets.ItemStack{cost})
}

func spendGrowthBundle(ctx context.Context, tx *sql.Tx, character characters.Profile, receipt string, gold int64, costs []assets.ItemStack) (assets.Writer, error) {
	backpack, err := playerBackpack(ctx, tx, character)
	if err != nil {
		return assets.Writer{}, err
	}
	writer, err := assets.LockCharacterTx(ctx, tx, backpack)
	if err != nil {
		return assets.Writer{}, err
	}
	charges := costs
	var wallet assets.WalletAmounts
	if gold > 0 {
		wallet = assets.WalletAmounts{assets.GoldCurrency: gold}
		if len(charges) == 0 {
			charges = []assets.ItemStack{{}}
		}
	}
	for i, cost := range charges {
		token := growthReceipt(receipt, i)
		spent, err := writer.Spend(ctx, assets.GoldCurrency, "growth", token, wallet, cost)
		if err != nil {
			return assets.Writer{}, err
		}
		if !spent {
			return assets.Writer{}, errGrowthMaterial
		}
		wallet = nil
	}
	return writer, nil
}

func growthReceipt(request string, index int) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d", request, index)))
}

func (s *Service) applyExperienceMaterials(ctx context.Context, tx *sql.Tx, character characters.Profile, request string, costs []assets.ItemStack) (growthView, error) {
	materials := s.growth.materials(characterXPTrack)
	added, err := experienceFrom(materials, costs)
	if err != nil || added == 0 {
		return growthView{}, postgres.ErrInvalid
	}
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	progress := saved.progress()
	if progress.Level >= progress.limit() {
		return growthView{}, errMaxCharacterLevel
	}
	if err := requireLivingGrowth(ctx, tx, character); err != nil {
		return growthView{}, err
	}
	template, _ := s.templates.lookup(character.Template)
	next, gold, overflow := progress.advance(s.growth.CharacterPrices[template.Rarity], progress.limit(), added)
	if next.Level == progress.Level {
		return growthView{}, errNoLevelGain
	}
	writer, err := spendGrowthBundle(ctx, tx, character, request, gold, costs)
	if err != nil {
		return growthView{}, err
	}
	updated, err := writeCharacterLevels(ctx, tx, character, next)
	if err != nil {
		return growthView{}, err
	}
	view, err := s.growthView(ctx, tx, updated)
	if err != nil {
		return growthView{}, err
	}
	if err := saveCharacterHealth(ctx, tx, character.AccountID, character.ID, view.Stats.MaxHealth); err != nil {
		return growthView{}, err
	}
	if change := makeExperienceChange(materials, overflow); len(change) > 0 {
		delivery, err := writer.DeliverReward(ctx, assets.GoldCurrency, "growth-change", request, nil, change)
		if err != nil {
			return growthView{}, err
		}
		view, err = s.growthView(ctx, tx, updated)
		if err != nil {
			return growthView{}, err
		}
		view.Change = &delivery
	}
	return view, nil
}

func requireLivingGrowth(ctx context.Context, tx *sql.Tx, character characters.Profile) error {
	health, err := readFormationHealth(ctx, tx, character.AccountID, character.ID)
	if err == nil && health != nil && *health == 0 {
		return errGrowthDefeated
	}
	return err
}

func (s *Service) checkGrowthBreakthrough(ctx context.Context, tx *sql.Tx, account string, state levelGrowth) error {
	if state.Breakthrough >= growthStages || state.Level != state.limit() {
		return errGrowthBreakthrough
	}
	var experience int64
	var unlocked int
	if err := tx.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1`, account).
		Scan(&experience, &unlocked); err != nil {
		return err
	}
	if s.progression.playerLevel(experience, unlocked) < s.growth.BreakthroughPlayerLevels[state.Breakthrough] {
		return errGrowthBreakthrough
	}
	return nil
}

func (s *Service) breakCharacterLimit(ctx context.Context, tx *sql.Tx, character characters.Profile, request string) (growthView, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return growthView{}, err
	}
	if err := requireLivingGrowth(ctx, tx, character); err != nil {
		return growthView{}, err
	}
	state := saved.progress()
	if err := s.checkGrowthBreakthrough(ctx, tx, character.AccountID, state); err != nil {
		return growthView{}, err
	}
	template, _ := s.templates.lookup(character.Template)
	price := s.growth.CharacterPrices[template.Rarity].BreakthroughGold[state.Breakthrough]
	if _, err := spendGrowthBundle(ctx, tx, character, request, price, template.Breakthroughs[state.Breakthrough]); err != nil {
		return growthView{}, err
	}
	state.Breakthrough++
	updated, err := writeCharacterLevels(ctx, tx, character, state)
	if err != nil {
		return growthView{}, err
	}
	return s.growthView(ctx, tx, updated)
}

func writeCharacterLevels(ctx context.Context, tx *sql.Tx, character characters.Profile, state levelGrowth) (characters.Profile, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return characters.Profile{}, err
	}
	document["level"] = json.RawMessage(fmt.Sprint(state.Level))
	document["experience"] = json.RawMessage(fmt.Sprint(state.Experience))
	document["breakthrough"] = json.RawMessage(fmt.Sprint(state.Breakthrough))
	data, err := json.Marshal(document)
	if err != nil {
		return characters.Profile{}, err
	}
	return characters.SaveLocked(ctx, tx, character.ID, data)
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
