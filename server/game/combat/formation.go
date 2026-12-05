package combat

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	FormationSize       = 3
	SwitchFighterAction = 7
	EditFormationSignal = "formation-edit"
	FormationPrepare    = "prepare"
	FormationApply      = "apply"
	FormationRelease    = "release"
	ProjectionNoSeat    = "seat_gone"
	ProjectionBusy      = "busy"
)

func ProjectionSeatGone() netcode.RoomSignalResult {
	return netcode.RoomSignalResult{Rejected: true, Payload: []byte(ProjectionNoSeat)}
}

type FormationMember struct {
	ID       string        `json:"id"`
	Template string        `json:"template"`
	Trial    bool          `json:"trial,omitempty"`
	Profile  PlayerProfile `json:"profile"`
}

func (m FormationMember) Alive() bool { return m.Profile.Health == nil || *m.Profile.Health > 0 }

type FormationAdmission struct {
	ID       string            `json:"id"`
	Active   string            `json:"active"`
	Revision uint64            `json:"revision,omitempty"`
	Members  []FormationMember `json:"members"`
}

func (f FormationAdmission) Validate() error {
	if !keys.Valid(f.ID, 64) || len(f.Members) == 0 || len(f.Members) > FormationSize {
		return errors.New("invalid formation admission")
	}
	var ids []string
	for _, member := range f.Members {
		if !keys.Valid(member.ID, 64) || !keys.Valid(member.Template, 64) || slices.Contains(ids, member.ID) || member.Profile.Formation != nil {
			return errors.New("invalid formation character")
		}
		if err := member.Profile.Validate(); err != nil {
			return err
		}
		ids = append(ids, member.ID)
	}
	if !slices.Contains(ids, f.Active) {
		return errors.New("active character is not in the formation")
	}
	return nil
}

type FormationEdit struct {
	Phase     string             `json:"phase"`
	Seat      netcode.ActorID    `json:"seat"`
	Token     string             `json:"token"`
	Formation FormationAdmission `json:"formation,omitzero"`
}

func DecodeFormationEdit(raw []byte) (FormationEdit, bool) {
	var edit FormationEdit
	if json.Unmarshal(raw, &edit) != nil || edit.Seat == 0 || !keys.Valid(edit.Token, 64) {
		return FormationEdit{}, false
	}
	if edit.Phase == FormationRelease {
		return edit, true
	}
	return edit, (edit.Phase == FormationPrepare || edit.Phase == FormationApply) &&
		edit.Formation.Revision != 0 && edit.Formation.Validate() == nil
}

// PreferredLivingMember keeps control on the current body if it remains eligible.
func (f FormationAdmission) PreferredLivingMember(current string, alive func(FormationMember) bool) string {
	var first string
	for _, member := range f.Members {
		if !alive(member) {
			continue
		}
		if member.ID == current {
			return current
		}
		if first == "" {
			first = member.ID
		}
	}
	return first
}

// NextLivingSlot searches in party order starting after the defeated fighter.
func NextLivingSlot(current, count int, available func(int) bool) int {
	if current < 0 || current >= count {
		return -1
	}
	for offset := 1; offset < count; offset++ {
		if slot := (current + offset) % count; available(slot) {
			return slot
		}
	}
	return -1
}

type FormationPassage struct {
	PassageCombat
	Formation *FormationAdmission `json:"formation,omitempty"`
}

type FormationProgress struct {
	ID            string           `json:"id"`
	Active        string           `json:"active"`
	Slots         []string         `json:"slots"`
	Revision      uint64           `json:"revision,omitempty"`
	Health        map[string]int32 `json:"health"`
	Dungeon       *DungeonProgress `json:"dungeon,omitempty"`
	Threatened    bool             `json:"threatened,omitempty"`
	BossEncounter bool             `json:"boss_encounter,omitempty"`
	ReviveReady   bool             `json:"revive_ready,omitempty"`
	Accident      string           `json:"accident,omitempty"`
}

func (p FormationProgress) AllDefeated() bool {
	if len(p.Slots) == 0 {
		return false
	}
	for _, slot := range p.Slots {
		if health, known := p.Health[slot]; !known || health > 0 {
			return false
		}
	}
	return true
}
