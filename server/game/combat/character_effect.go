package combat

import (
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const CharacterRevivalEffectSignal = "character-revival-effect"

// RevivalEffect joins the one-time life change and its reapplication rule.
type RevivalEffect struct {
	Key         string        `json:"key"`
	Health      int32         `json:"health"`
	Restriction TimedBuffRule `json:"restriction"`
}

func (effect RevivalEffect) Valid() bool {
	return keys.Valid(effect.Key, 64) && effect.Health > 0 && effect.Health <= 1_000_000 && effect.Restriction.Valid()
}

type RevivalEffectCommand struct {
	Seat      netcode.ActorID `json:"seat"`
	Character string          `json:"character_id"`
	InCombat  bool            `json:"allow_in_combat,omitempty"`
	Formation string          `json:"formation_id,omitempty"`
	Revision  uint64          `json:"revision,omitempty"`
	Health    int32           `json:"health,omitempty"`
}

func DecodeRevivalEffectCommand(raw []byte) (RevivalEffectCommand, bool) {
	var cmd RevivalEffectCommand
	if json.Unmarshal(raw, &cmd) != nil || cmd.Seat == 0 || !keys.Valid(cmd.Character, 64) {
		return RevivalEffectCommand{}, false
	}
	if cmd.Revision == 0 {
		return cmd, cmd.Formation == "" && cmd.Health == 0
	}
	return cmd, keys.Valid(cmd.Formation, 64) && cmd.Health > 0 && cmd.Health <= 1_000_000
}

// RevivalEffectTarget reports the eligible target and the live party vitals
// at authorization time, before the effect and cost are committed.
type RevivalEffectTarget struct {
	FormationProgress
	MaxHealth int32 `json:"max_health"`
}

func (target RevivalEffectTarget) ValidFor(character string) bool {
	if !keys.Valid(target.ID, 64) || target.MaxHealth < 1 || target.MaxHealth > 1_000_000 || len(target.Slots) > FormationSize ||
		character == target.Active || target.Health[target.Active] <= 0 || !slices.Contains(target.Slots, target.Active) ||
		!slices.Contains(target.Slots, character) || target.Health[character] != 0 {
		return false
	}
	for _, id := range target.Slots {
		health, found := target.Health[id]
		if !found || !keys.Valid(id, 64) || health < 0 || health > 1_000_000 {
			return false
		}
	}
	return true
}

func RevivalEffectResult(command RevivalEffectCommand, target RevivalEffectTarget) netcode.RoomSignalResult {
	if !target.ValidFor(command.Character) {
		return netcode.RoomSignalResult{Rejected: true}
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return netcode.RoomSignalResult{Rejected: true}
	}
	return netcode.RoomSignalResult{Payload: raw}
}
