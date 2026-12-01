package game

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

const (
	IntroStage       = "arrival"
	ExplorationStage = "exploration"
)

// PlayerSave identifies the player's one campaign, its protagonist and owned
// world. Character growth, assets and social links stay in their own stores.
type PlayerSave struct {
	ProtagonistID string                  `json:"protagonist_id"`
	WorldID       string                  `json:"world_id"`
	WorldMode     string                  `json:"world_mode"`
	WorldLevel    int                     `json:"world_level"`
	StoryStage    string                  `json:"story_stage"`
	Position      worlds.PersonalPosition `json:"position"`
}

// PlayerStart is the validated game content used whenever a player registers.
type PlayerStart struct {
	template characters.Template
	mode     string
	position worlds.PersonalPosition
}

type PlayerStartDefinition struct {
	Template string                  `json:"character_template"`
	World    string                  `json:"world"`
	Position worlds.PersonalPosition `json:"position"`
}

func (start PlayerStart) Definition() PlayerStartDefinition {
	return PlayerStartDefinition{Template: start.template.Key, World: start.mode, Position: start.position}
}

func NewPlayerStart(templates TemplateCatalog, templateKey string, layout exploration.Layout) (PlayerStart, error) {
	spec, found := templates.lookup(templateKey)
	if !found || spec.UnlockCost != nil {
		return PlayerStart{}, fmt.Errorf("gameplay.starting_character %q must name an available starter template", templateKey)
	}
	spawn := layout.Camp
	if layout.PlayerStart != nil {
		spawn = *layout.PlayerStart
	}
	if layout.Parent != "" || layout.Spatial != nil || !layout.Walkable(spawn) {
		return PlayerStart{}, fmt.Errorf("starting world %q must be a personal map with a walkable starting point", layout.Key)
	}
	return PlayerStart{template: spec.public(), mode: layout.Key,
		position: worlds.PersonalPosition{X: spawn.X, Z: spawn.Z}}, nil
}

func (start PlayerStart) Initialize(ctx context.Context, tx *sql.Tx, account identity.Account) (characters.Profile, error) {
	character, err := characters.Create(ctx, tx, account.ID, account.DisplayName, start.template.Key, start.template.Initial)
	if err != nil {
		return characters.Profile{}, err
	}
	world, err := worlds.CreateTx(ctx, tx, account.ID, start.mode, true, []byte("{}"))
	if err != nil {
		return characters.Profile{}, worlds.StateError(err)
	}
	if err := worlds.WritePersonalPosition(ctx, tx, world.ID, character.ID, start.mode, start.position); err != nil {
		return characters.Profile{}, err
	}
	err = writePlayerSave(ctx, tx, account.ID, PlayerSave{
		ProtagonistID: character.ID, WorldID: world.ID, WorldLevel: 1, StoryStage: IntroStage,
	})
	return character, err
}

func writePlayerSave(ctx context.Context, tx *sql.Tx, account string, save PlayerSave) error {
	result, err := tx.ExecContext(ctx, `INSERT INTO player_saves (account_id, protagonist_id, world_id, world_level, story_stage)
		SELECT c.account_id,c.id,w.id,$4,$5 FROM characters c JOIN world_states w ON w.owner_id=c.account_id
		WHERE c.id=$2 AND c.account_id=$1 AND w.id=$3 AND w.personal
		ON CONFLICT (account_id) DO UPDATE
		SET protagonist_id=EXCLUDED.protagonist_id, world_id=EXCLUDED.world_id,
		    world_level=EXCLUDED.world_level, story_stage=EXCLUDED.story_stage`,
		account, save.ProtagonistID, save.WorldID, save.WorldLevel, save.StoryStage)
	return postgres.ChangedRevision(result, err)
}

func readPlayerSave(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account string) (PlayerSave, error) {
	var save PlayerSave
	err := db.QueryRowContext(ctx, `SELECT s.protagonist_id,s.world_id,w.mode_key,s.world_level,s.story_stage,p.x,p.y,p.z
		FROM player_saves s JOIN world_states w ON w.id=s.world_id
		JOIN personal_world_positions p ON p.world_id=w.id AND p.mode_key=w.mode_key AND p.character_id=s.protagonist_id
		WHERE s.account_id=$1`, account).Scan(&save.ProtagonistID, &save.WorldID, &save.WorldMode,
		&save.WorldLevel, &save.StoryStage, &save.Position.X, &save.Position.Y, &save.Position.Z)
	return save, err
}

func (s *Service) registerPlayerSave(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		save, err := readPlayerSave(r.Context(), s.Store.DB(), user.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return postgres.ErrNotFound
		}
		return httpjson.OK(w, save, err)
	})
	routes.Protect("PUT /v1/player-save/intro", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		ctx := r.Context()
		save, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) (PlayerSave, error) {
			if err := identity.LockAccounts(ctx, tx, user.ID); err != nil {
				return PlayerSave{}, err
			}
			if err := identity.LockGameSession(ctx, tx, user); err != nil {
				return PlayerSave{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE player_saves SET story_stage=$2
				WHERE account_id=$1 AND story_stage=$3`, user.ID, ExplorationStage, IntroStage); err != nil {
				return PlayerSave{}, err
			}
			return readPlayerSave(ctx, tx, user.ID)
		})
		if errors.Is(err, sql.ErrNoRows) {
			return postgres.ErrNotFound
		}
		return httpjson.OK(w, save, err)
	})
}
