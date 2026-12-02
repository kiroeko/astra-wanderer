package combat

import (
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	FormationSize       = 3
	SwitchFighterAction = 7
	EditFormationSignal = "formation-edit"
)

type FormationMember struct {
	ID       string        `json:"id"`
	Template string        `json:"template"`
	Profile  PlayerProfile `json:"profile"`
}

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
	Seat      netcode.ActorID    `json:"seat"`
	Formation FormationAdmission `json:"formation"`
}

type FormationPassage struct {
	PassageCombat
	Formation *FormationAdmission `json:"formation,omitempty"`
}

type FormationProgress struct {
	ID       string            `json:"id"`
	Active   string            `json:"active"`
	Slots    []string          `json:"slots"`
	Revision uint64            `json:"revision,omitempty"`
	Health   map[string]int32  `json:"health"`
	Control  *FormationControl `json:"control,omitempty"`
	Dungeon  *DungeonProgress  `json:"dungeon,omitempty"`
}

type FormationControl struct {
	Since netcode.Tick      `json:"since"`
	Rate  uint32            `json:"rate"`
	Ticks map[string]uint64 `json:"ticks"`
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
