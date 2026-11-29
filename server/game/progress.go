package game

import (
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func CharacterLevel(character backend.Character) int {
	saved, err := readGrowthSave(character)
	if err != nil {
		return 1
	}
	return saved.level()
}

func PersonalPositionAdmission(templates TemplateCatalog, growth GrowthRules) func(backend.Character, *backend.PersonalPosition) ([]byte, error) {
	return func(character backend.Character, point *backend.PersonalPosition) ([]byte, error) {
		var spawn *combat.SpawnPosition
		if point != nil {
			spawn = &combat.SpawnPosition{X: point.X, Z: point.Z}
		}
		return characterAdmission(character, templates, growth, "", spawn)
	}
}

func characterAdmission(character backend.Character, templates TemplateCatalog, growth GrowthRules, mapID string, spawn *combat.SpawnPosition) ([]byte, error) {
	saved, err := readGrowthSave(character)
	if err != nil {
		return nil, errors.Join(backend.ErrInvalid, err)
	}
	profile := growth.profile(saved)
	spec, _ := templates.lookup(character.Template)
	profile.ProjectileActions = spec.ProjectileActions
	if point, found := saved.Positions[mapID]; spawn == nil && mapID != "" && found {
		spawn = &point
	}
	profile.Spawn = spawn
	if err := profile.Validate(); err != nil {
		return nil, errors.Join(backend.ErrInvalid, err)
	}
	return json.Marshal(profile)
}

// PositionProgress adapts a persistent character profile to a named map.
// The arena, for example, restores position and base attributes while the
// simulation owns current health, timed buffs and attack cooldowns.
func PositionProgress(mapID string, templates TemplateCatalog, growth GrowthRules) (func(backend.Character) ([]byte, error), func(backend.Character, netcode.ActorState) (json.RawMessage, error)) {
	admission := func(character backend.Character) ([]byte, error) {
		return characterAdmission(character, templates, growth, mapID, nil)
	}
	checkpoint := func(character backend.Character, actor netcode.ActorState) (json.RawMessage, error) {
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
		position := combat.SpawnPosition{X: actor.X, Z: actor.Z}
		if value, found := positions[mapID]; found {
			var previous combat.SpawnPosition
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
