package combat

import (
	"encoding/json"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const GrowthSignal = "character-growth"

type FormationHold struct {
	Token string       `json:"token"`
	Until netcode.Tick `json:"until"`
}

func HoldFormation(token string, tick netcode.Tick, rate uint32) *FormationHold {
	return &FormationHold{Token: token, Until: tick + 5*netcode.Tick(rate)}
}

func (h *FormationHold) Held(tick netcode.Tick) bool { return h != nil && tick < h.Until }

func (h *FormationHold) Matches(token string) bool { return h != nil && h.Token == token }

func (h *FormationHold) Allows(tick netcode.Tick, recovering, inCombat, allowCombat bool) bool {
	return !h.Held(tick) && !recovering && (!inCombat || allowCombat)
}

type GrowthCommand struct {
	Phase     string             `json:"phase"`
	Seat      netcode.ActorID    `json:"seat"`
	Token     string             `json:"token"`
	Formation FormationAdmission `json:"formation,omitzero"`
	Benched   []FormationMember  `json:"benched,omitempty"`
	Heal      string             `json:"heal,omitempty"`
}

type GrowthSnapshot struct {
	ID     string           `json:"id"`
	Active string           `json:"active"`
	Slots  []string         `json:"slots"`
	Health map[string]int32 `json:"health"`
}

func DecodeGrowthCommand(raw []byte) (GrowthCommand, bool) {
	var command GrowthCommand
	if json.Unmarshal(raw, &command) != nil || command.Seat == 0 || !keys.Valid(command.Token, 64) {
		return GrowthCommand{}, false
	}
	switch command.Phase {
	case "prepare", "release":
		return command, true
	case "apply":
		if command.Formation.Revision == 0 || command.Formation.Validate() != nil ||
			slices.ContainsFunc(command.Formation.Members, func(member FormationMember) bool { return member.Trial }) {
			return GrowthCommand{}, false
		}
		for _, member := range command.Benched {
			if member.Trial || member.Profile.Health == nil || !keys.Valid(member.ID, 64) ||
				member.Profile.Formation != nil || member.Profile.Validate() != nil {
				return GrowthCommand{}, false
			}
		}
		return command, true
	default:
		return GrowthCommand{}, false
	}
}

func GrowthResult(snapshot GrowthSnapshot) netcode.RoomSignalResult {
	raw, err := json.Marshal(snapshot)
	if err != nil || len(raw) > netcode.MaxRoomSignalBytes {
		return netcode.RoomSignalResult{Rejected: true}
	}
	return netcode.RoomSignalResult{Payload: raw}
}
