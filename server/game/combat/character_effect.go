package combat

import (
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const CharacterEffectSignal = "character-effect"

const FoodEffectHoldSeconds = 8

type CharacterEffectHold struct {
	Token     string
	Character string
	Until     netcode.Tick
}

func (hold *CharacterEffectHold) Holds(character string, tick netcode.Tick) bool {
	return hold != nil && tick < hold.Until && hold.Character == character
}

func (hold *CharacterEffectHold) Matches(token string) bool {
	return hold != nil && hold.Token == token
}

// CharacterEffect is a reusable character effect. Revive changes a downed
// character's life. Other health changes heal a living character.
type CharacterEffect struct {
	Key         string        `json:"key"`
	Health      int32         `json:"health,omitempty"`
	Revive      bool          `json:"revive,omitempty"`
	Restriction TimedBuffRule `json:"buff,omitzero"`
}

func (effect CharacterEffect) Valid() bool {
	return keys.Valid(effect.Key, 64) && effect.Health >= 0 && effect.Health <= 1_000_000 &&
		(!effect.Revive || effect.Health > 0) && (effect.Health > 0 || effect.Restriction.Key != "") &&
		(effect.Restriction == (TimedBuffRule{}) || effect.Restriction.Valid())
}

func (effect CharacterEffect) HealthAfter(current, maximum int32) int32 {
	if (current == 0) != effect.Revive {
		return current
	}
	return min(maximum, current+effect.Health)
}

type EffectTarget string

const (
	EffectDowned EffectTarget = "downed"
	EffectLiving EffectTarget = "living"
	EffectActive EffectTarget = "active"
)

type CharacterEffectCommand struct {
	Phase     string          `json:"phase"`
	Token     string          `json:"token"`
	Seat      netcode.ActorID `json:"seat"`
	Character string          `json:"character_id"`
	InCombat  bool            `json:"allow_in_combat,omitempty"`
	Formation string          `json:"formation_id,omitempty"`
	Revision  uint64          `json:"revision,omitempty"`
	Health    int32           `json:"health,omitempty"`
	Target    EffectTarget    `json:"target,omitempty"`
	Buffs     []LiveBuff      `json:"buffs,omitempty"`
}

func DecodeCharacterEffectCommand(raw []byte) (CharacterEffectCommand, bool) {
	var cmd CharacterEffectCommand
	if json.Unmarshal(raw, &cmd) != nil || cmd.Seat == 0 || !keys.Valid(cmd.Token, 64) {
		return CharacterEffectCommand{}, false
	}
	if cmd.Phase == FormationRelease {
		return cmd, true
	}
	if !keys.Valid(cmd.Character, 64) {
		return CharacterEffectCommand{}, false
	}
	if cmd.Target != EffectDowned && cmd.Target != EffectLiving && cmd.Target != EffectActive {
		return CharacterEffectCommand{}, false
	}
	if cmd.Phase == FormationPrepare {
		return cmd, cmd.Revision == 0 && cmd.Formation == "" && cmd.Health == 0
	}
	return cmd, cmd.Phase == FormationApply && cmd.Revision != 0 && keys.Valid(cmd.Formation, 64) && cmd.Health >= 0 && cmd.Health <= 1_000_000 && validStoredBuffLayers(cmd.Buffs)
}

// CharacterEffectTarget reports the eligible target and the live party vitals
// at authorization time, before the effect and cost are committed.
type CharacterEffectTarget struct {
	FormationProgress
	MaxHealth int32 `json:"max_health"`
}

func (target CharacterEffectTarget) ValidFor(character string, policy EffectTarget) bool {
	if !keys.Valid(target.ID, 64) || target.MaxHealth < 1 || target.MaxHealth > 1_000_000 || len(target.Slots) > FormationSize ||
		target.Health[target.Active] <= 0 || !slices.Contains(target.Slots, target.Active) || !slices.Contains(target.Slots, character) {
		return false
	}
	if policy == EffectDowned && target.Health[character] != 0 || policy != EffectDowned && target.Health[character] <= 0 ||
		policy == EffectActive && character != target.Active {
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

func CharacterEffectResult(command CharacterEffectCommand, target CharacterEffectTarget) netcode.RoomSignalResult {
	if !target.ValidFor(command.Character, command.Target) {
		return netcode.RoomSignalResult{Rejected: true}
	}
	raw, err := json.Marshal(target)
	if err != nil {
		return netcode.RoomSignalResult{Rejected: true}
	}
	return netcode.RoomSignalResult{Payload: raw}
}
