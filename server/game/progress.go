package game

import (
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func CharacterLevel(character characters.Profile) int {
	saved, err := roles.Read(character)
	if err != nil {
		return 1
	}
	return saved.CurrentLevel()
}

func PersonalPositionAdmission(templates roles.TemplateCatalog, growth GrowthRules) func(characters.Profile, *worlds.PersonalPosition) ([]byte, error) {
	return func(character characters.Profile, point *worlds.PersonalPosition) ([]byte, error) {
		return characterAdmission(character, templates, growth, "", point)
	}
}

func characterAdmission(character characters.Profile, templates roles.TemplateCatalog, growth GrowthRules, mapID string, spawn *netcode.SpatialPosition) ([]byte, error) {
	saved, err := roles.Read(character)
	if err != nil {
		return nil, errors.Join(postgres.ErrInvalid, err)
	}
	// A room's initial admission gets the character document without inventory.
	// The gameplay admission reads the owned equipment or uses the frozen lineup.
	saved.Growth.Equipment = nil
	return encodeCharacterAdmission(character, templates, growth, saved, mapID, spawn)
}

func encodeCharacterAdmission(character characters.Profile, templates roles.TemplateCatalog, growth GrowthRules, saved roles.Save, mapID string, spawn *netcode.SpatialPosition) ([]byte, error) {
	spec, _ := templates.Lookup(character.Template)
	profile, err := growth.profile(saved, spec)
	if err != nil {
		return nil, err
	}
	profile.ProjectileActions = spec.ProjectileActions
	if point, found := saved.Positions[mapID]; spawn == nil && mapID != "" && found {
		spawn = &point
	}
	if spawn != nil {
		profile.Spawn = &combat.SpawnPosition{X: spawn.X, Z: spawn.Z}
		profile.SpawnY = spawn.Y
	}
	if err := profile.Validate(); err != nil {
		return nil, errors.Join(postgres.ErrInvalid, err)
	}
	return json.Marshal(profile)
}

// PositionProgress adapts a persistent character profile to a named map.
// The arena, for example, restores position and base attributes while the
// simulation owns current health, timed buffs and attack cooldowns.
func PositionProgress(mapID string, templates roles.TemplateCatalog, growth GrowthRules) (func(characters.Profile) ([]byte, error), func(characters.Profile, netcode.ActorState) (json.RawMessage, error)) {
	admission := func(character characters.Profile) ([]byte, error) {
		return characterAdmission(character, templates, growth, mapID, nil)
	}
	checkpoint := func(character characters.Profile, actor netcode.ActorState) (json.RawMessage, error) {
		var data map[string]json.RawMessage
		if err := json.Unmarshal(character.Save.Data, &data); err != nil {
			return nil, err
		}
		positions := make(map[string]json.RawMessage)
		if value, found := data["positions"]; found {
			if err := json.Unmarshal(value, &positions); err != nil {
				return nil, err
			}
			if positions == nil {
				positions = make(map[string]json.RawMessage)
			}
		}
		position := netcode.SpatialPosition{X: actor.X, Y: actor.Y, Z: actor.Z}
		if value, found := positions[mapID]; found {
			var previous netcode.SpatialPosition
			if err := json.Unmarshal(value, &previous); err != nil {
				return nil, err
			}
			if previous == position {
				return nil, nil
			}
		}
		encoded, err := json.Marshal(position)
		if err != nil {
			return nil, err
		}
		positions[mapID] = encoded
		data["positions"], err = json.Marshal(positions)
		if err != nil {
			return nil, err
		}
		return json.Marshal(data)
	}
	return admission, checkpoint
}
