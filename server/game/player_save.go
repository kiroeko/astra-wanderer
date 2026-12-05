package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/shop"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// PlayerSave identifies the player's campaign, protagonist and last permanent
// world. Character growth, assets and social links stay in their own stores.
type PlayerSave struct {
	WorldProgress
	ProtagonistID     string                  `json:"protagonist_id"`
	WorldID           string                  `json:"world_id"`
	WorldMode         string                  `json:"world_mode"`
	ResumeMap         string                  `json:"resume_map"`
	ResumeCharacterID string                  `json:"resume_character_id"`
	Position          worlds.PersonalPosition `json:"position"`
	SafeMap           string                  `json:"safe_map"`
	SafePosition      worlds.PersonalPosition `json:"safe_position"`
	Away              bool                    `json:"away"`
	Health            *int32                  `json:"health,omitempty"`
	RevivalMap        string                  `json:"revival_map,omitempty"`
	RevivalPoint      string                  `json:"revival_point,omitempty"`
	RequiredQuest     *QuestView              `json:"required_quest,omitempty"`
	MainQuest         *QuestView              `json:"main_quest,omitempty"`
	ActiveQuests      []QuestView             `json:"active_quests,omitempty"`
	Dialogue          *QuestDialogue          `json:"dialogue,omitempty"`
	questLanding      *questLandingReceipt
	visitOrigin       *visitOrigin
	homeLanding       *visitOrigin
	dungeonRoom       string
}

type QuestDialogue struct {
	Quest string `json:"quest"`
	Step  string `json:"step"`
	Mode  string `json:"mode"`
	Scene string `json:"scene"`
	Node  string `json:"node"`
}

// PlayerStart is the validated game content used whenever a player registers.
type PlayerStart struct {
	template        characters.Template
	mode            string
	position        worlds.PersonalPosition
	quests          questCatalog
	objectives      objectives.Catalog
	progression     PlayerProgressRules
	stamina         stamina.Rules
	profiles        profile.Rules
	initialAffinity []AffinityUnlock
	inventory       assets.InventoryRules
	shop            shop.Catalog
	worldPolicies   map[string]WorldPolicy
	homes           map[string]bool
}

type PlayerStartDefinition struct {
	Template      string                  `json:"character_template"`
	World         string                  `json:"world"`
	Position      worlds.PersonalPosition `json:"position"`
	Quests        []QuestDefinition       `json:"quests"`
	Objectives    []objectives.Definition `json:"objectives,omitempty"`
	Progression   PlayerProgressRules     `json:"player_progression"`
	Stamina       stamina.Rules           `json:"stamina"`
	Profiles      profile.Rules           `json:"profiles"`
	Inventory     assets.InventoryRules   `json:"inventory"`
	Shop          []shop.Offer            `json:"shop,omitempty"`
	WorldPolicies map[string]WorldPolicy  `json:"world_policies"`
}

func (start PlayerStart) Definition() PlayerStartDefinition {
	return PlayerStartDefinition{Template: start.template.Key, World: start.mode, Position: start.position,
		Quests: cloneQuests(start.quests), Objectives: start.objectives.Definitions(), Progression: start.progression.clone(),
		Stamina: start.stamina.Clone(), Profiles: start.profiles.Clone(), Inventory: start.inventoryRules(),
		Shop: start.shop.Definitions(), WorldPolicies: maps.Clone(start.worldPolicies)}
}

func NewPlayerStart(templates TemplateCatalog, templateKey string, layout exploration.Layout) (PlayerStart, error) {
	spec, found := templates.lookup(templateKey)
	if !found || spec.public().RequiresAcquisition {
		return PlayerStart{}, fmt.Errorf("gameplay.starting_character %q must name an available starter template", templateKey)
	}
	spawn := mapStart(&layout)
	if layout.Parent != "" || layout.Home || !layout.ValidDungeonPosition(spatial.Point(spawn)) {
		return PlayerStart{}, fmt.Errorf("starting world %q must be a personal map with a walkable starting point", layout.Key)
	}
	start := PlayerStart{template: spec.public(), mode: layout.Key,
		position: spawn, quests: defaultQuests(layout, spatial.Point(spawn)),
		stamina: stamina.DefaultRules(), profiles: profile.DefaultRules()}
	return start.WithProgression(nil)
}

func (start PlayerStart) Initialize(ctx context.Context, tx *sql.Tx, account identity.Account) (characters.Profile, error) {
	character, err := characters.Create(ctx, tx, account.ID, account.DisplayName, start.template.Key, start.template.Initial)
	if err != nil {
		return characters.Profile{}, err
	}
	world, err := unlockMainWorld(ctx, tx, account.ID, start.mode, start.position)
	if err != nil {
		return characters.Profile{}, worlds.StateError(err)
	}
	if err := worlds.WritePersonalPosition(ctx, tx, world.ID, character.ID, start.mode, start.position); err != nil {
		return characters.Profile{}, err
	}
	if err := writePlayerSave(ctx, tx, account.ID, PlayerSave{ProtagonistID: character.ID, WorldID: world.ID, ResumeMap: start.mode,
		ResumeCharacterID: character.ID}); err != nil {
		return characters.Profile{}, err
	}
	if err := assets.BindBackpackTx(ctx, tx, account.ID, character.ID); err != nil {
		return characters.Profile{}, err
	}
	if err := start.stamina.InitializeTx(ctx, tx, account.ID); err != nil {
		return characters.Profile{}, err
	}
	if err := start.profiles.InitializeTx(ctx, tx, account.ID); err != nil {
		return characters.Profile{}, err
	}
	if err := grantAffinityCosmetics(ctx, tx, start.profiles, account.ID, start.initialAffinity, 1); err != nil {
		return characters.Profile{}, err
	}
	if err := start.objectives.RecordStateTx(ctx, tx, account.ID, objectives.PlayerLevel, 1); err != nil {
		return characters.Profile{}, err
	}
	if err := start.objectives.RecordStateTx(ctx, tx, account.ID, objectives.OwnedCharacters, 1); err != nil {
		return characters.Profile{}, err
	}
	if _, err := formations.SaveTx(ctx, tx, account.ID, formations.Preset{Name: "编队 1", Characters: []string{character.ID}, Active: true}); err != nil {
		return characters.Profile{}, err
	}
	for _, quest := range start.quests {
		if quest.AutoAccept {
			if err := acceptQuest(ctx, tx, account.ID, quest); err != nil {
				return characters.Profile{}, err
			}
			if quest.entryTrigger() == questEnterOnAccept {
				if err := setQuestParticipation(ctx, tx, account.ID, quest.Key, true); err != nil {
					return characters.Profile{}, err
				}
				if quest.Kind == "main" {
					if err := openMainQuestRun(ctx, tx, account.ID, quest.Key, world.ID); err != nil {
						return characters.Profile{}, err
					}
				}
			}
		}
	}
	return character, nil
}

func writePlayerSave(ctx context.Context, tx *sql.Tx, account string, save PlayerSave) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO player_saves (account_id,protagonist_id,world_id,resume_character_id,away,resume_map_key)
		SELECT c.account_id,c.id,w.id,resume.id,$5,$6 FROM characters c JOIN world_states w ON w.owner_id=c.account_id
		JOIN player_main_worlds home ON home.world_id=w.id
		JOIN characters resume ON resume.account_id=c.account_id AND resume.id=$4
		WHERE c.id=$2 AND c.account_id=$1 AND w.id=$3 AND w.personal
		ON CONFLICT (account_id) DO UPDATE
		SET protagonist_id=EXCLUDED.protagonist_id, world_id=EXCLUDED.world_id,
		    resume_character_id=EXCLUDED.resume_character_id,away=EXCLUDED.away,resume_map_key=EXCLUDED.resume_map_key`,
		account, save.ProtagonistID, save.WorldID, save.ResumeCharacterID, save.Away, save.ResumeMap)
	return postgres.ChangedRevision(result, err)
}

func readPlayerSave(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string) (PlayerSave, error) {
	var save PlayerSave
	var questLanding, origin, homeLanding []byte
	err := db.QueryRowContext(ctx, `SELECT s.protagonist_id,s.world_id,w.mode_key,s.resume_map_key,s.world_level,
		s.player_experience,s.unlocked_world_level,s.world_change_after,
		COALESCE(s.resume_character_id,s.protagonist_id),s.away,safe.map_key,safe.x,safe.y,safe.z,
		COALESCE(beacon.map_key,''),COALESCE(beacon.point_key,''),v.health,
		CASE WHEN s.away THEN safe.x ELSE COALESCE(p.x,safe.x) END,
		CASE WHEN s.away THEN safe.y ELSE COALESCE(p.y,safe.y) END,
		CASE WHEN s.away THEN safe.z ELSE COALESCE(p.z,safe.z) END,s.quest_landing,s.visit_origin,s.home_landing,s.dungeon_room
		FROM player_saves s JOIN world_states w ON w.id=s.world_id
		JOIN player_world_safe_points safe ON safe.world_id=w.id AND safe.account_id=s.account_id
		LEFT JOIN personal_world_positions p ON p.world_id=w.id AND p.mode_key=s.resume_map_key AND p.character_id=COALESCE(s.resume_character_id,s.protagonist_id)
		LEFT JOIN player_character_vitals v ON v.character_id=COALESCE(s.resume_character_id,s.protagonist_id)`+latestBeaconJoin+`
		WHERE s.account_id=$1`, account).Scan(&save.ProtagonistID, &save.WorldID, &save.WorldMode, &save.ResumeMap,
		&save.WorldLevel, &save.PlayerExperience, &save.UnlockedWorldLevel, &save.WorldChangeAfter,
		&save.ResumeCharacterID, &save.Away, &save.SafeMap, &save.SafePosition.X, &save.SafePosition.Y,
		&save.SafePosition.Z, &save.RevivalMap, &save.RevivalPoint, &save.Health,
		&save.Position.X, &save.Position.Y, &save.Position.Z, &questLanding, &origin, &homeLanding, &save.dungeonRoom)
	if err == nil && len(questLanding) != 0 {
		err = json.Unmarshal(questLanding, &save.questLanding)
		if save.questLanding != nil {
			save.Position = save.questLanding.Position
		}
	}
	if err == nil && len(origin) != 0 {
		err = json.Unmarshal(origin, &save.visitOrigin)
	}
	if err == nil && len(homeLanding) != 0 {
		err = json.Unmarshal(homeLanding, &save.homeLanding)
	}
	return save, err
}

func (s *Service) registerPlayerSave(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		save, err := s.playerSaveView(r.Context(), user.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return postgres.ErrNotFound
		}
		return httpjson.OK(w, save, err)
	})
	routes.Protect("POST /v1/player-save/continue", s.continuePlayer)
	routes.Protect("PUT /v1/player-save/world-level", s.putWorldLevel)
	s.registerMainWorlds(routes)
}

func (s *Service) continuePlayer(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
	ctx := r.Context()
	save, err := s.playerSaveView(ctx, user.ID)
	if postgres.IsMissing(err) {
		return postgres.ErrNotFound
	}
	if err != nil {
		return err
	}
	if grant, err := s.readRevivalGrant(ctx, user); err == nil {
		return httpjson.OK(w, struct {
			Grant admission.Grant `json:"grant"`
		}{Grant: grant}, nil)
	} else if !postgres.IsMissing(err) {
		return err
	}
	if grant, err := s.continueWorldPassage(ctx, user, save); err == nil {
		return httpjson.OK(w, struct {
			Grant admission.Grant `json:"grant"`
		}{Grant: grant}, nil)
	} else if !postgres.IsMissing(err) {
		return err
	}
	if save.dungeonRoom != "" {
		save, err = s.resumeAfterDungeon(ctx, user, save)
		if err != nil {
			return err
		}
	} else if save.visitOrigin != nil {
		save, err = s.chooseVisitReturn(ctx, user, save)
		if err != nil {
			return err
		}
	}
	if home := save.homeLanding; home != nil && s.enabledHomes[home.Mode] && save.RequiredQuest == nil && save.MainQuest == nil {
		grant, err := s.VisitSavedWorldAt(ctx, user, save.ProtagonistID, home.World, home.Mode, home.Position)
		return httpjson.OK(w, struct {
			Grant admission.Grant `json:"grant"`
		}{grant}, err)
	}
	enter, mode := s.OpenOwnedWorld, save.WorldMode
	if save.RequiredQuest == nil {
		active := save.MainQuest
		if active == nil {
			index := slices.IndexFunc(save.ActiveQuests, func(quest QuestView) bool { return quest.restrictsActivity() })
			if index >= 0 {
				active = &save.ActiveQuests[index]
			}
		}
		if active != nil && active.Current != nil {
			mode = active.Current.Mode
		} else if save.Dialogue != nil {
			mode = save.Dialogue.Mode
		} else {
			clear := false
			if !save.Away && s.inMainWorldMap(save.WorldMode, save.ResumeMap) {
				clear, err = s.worldLandingClear(ctx, s.Store.DB(), save.WorldID, save.ResumeMap, save.Position)
				if err != nil {
					return err
				}
			}
			if clear {
				mode = save.ResumeMap
			} else {
				landing, err := s.safeWorldLanding(ctx, s.Store.DB(), MainWorld{ID: save.WorldID, Mode: save.WorldMode,
					SafeMap: save.SafeMap, SafePosition: save.SafePosition, RevivalMap: save.RevivalMap, RevivalPoint: save.RevivalPoint})
				if err != nil {
					return err
				}
				mode = landing.Mode
			}
		}
		mode, err = s.resumeDefeatedWorld(ctx, user.ID, save, mode)
		if err != nil {
			return err
		}
		if active != nil && mode == active.RoomVariant {
			enter = func(ctx context.Context, user identity.Identity, character, mode string) (admission.Grant, error) {
				return s.openQuestWorld(ctx, user, character, active.Key, mode, active.Attempt)
			}
		} else if layout := s.layouts[mode]; layout != nil && layout.Parent != "" {
			enter = s.OpenOwnedWorldMap
		} else if mode != save.WorldMode && !s.worldPolicies[mode].UsesSavedWorld() {
			enter = s.openUnlistedActivity
		}
	}
	if enter == nil {
		return postgres.ErrNotFound
	}
	grant, err := enter(ctx, user, save.ProtagonistID, mode)
	return httpjson.OK(w, struct {
		Grant    admission.Grant `json:"grant"`
		Dialogue *QuestDialogue  `json:"dialogue,omitempty"`
	}{Grant: grant, Dialogue: save.Dialogue}, err)
}

func (start PlayerStart) WithStamina(config *stamina.Rules) (PlayerStart, error) {
	rules, err := stamina.Resolve(config)
	if err != nil {
		return PlayerStart{}, err
	}
	start.stamina = rules
	return start, nil
}

func (start PlayerStart) WithShop(offers []shop.Offer) (PlayerStart, error) {
	catalog, err := shop.Resolve(offers, start.inventoryRules())
	if err != nil {
		return PlayerStart{}, err
	}
	start.shop = catalog
	return start, nil
}
