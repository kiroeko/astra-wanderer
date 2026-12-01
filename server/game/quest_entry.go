package game

import (
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

const (
	questEnterOnAccept = "on_accept"
	questEnterManual   = "manual"
	questEnterInteract = "interact"
)

var errQuestEntry = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "quest_entry_unmet",
	Message: "the quest's entry requirements have not been met"}

type QuestEntry struct {
	Trigger  string              `json:"trigger"`
	Location *QuestEntryLocation `json:"location,omitempty"`
}

type QuestEntryLocation struct {
	Mode        string                  `json:"mode"`
	Interaction string                  `json:"interaction_key"`
	Position    netcode.SpatialPosition `json:"position"`
	Radius      int32                   `json:"radius"`
}

func (quest QuestDefinition) entryTrigger() string {
	if quest.Entry != nil {
		return quest.Entry.Trigger
	}
	if quest.Required {
		return questEnterOnAccept
	}
	return questEnterManual
}

func (quest QuestDefinition) validateEntry(layouts map[string]*exploration.Layout) error {
	trigger := quest.entryTrigger()
	if quest.Kind == "main" && !quest.Required && trigger != questEnterInteract {
		return fmt.Errorf("main quest %q needs an interaction in its permanent world", quest.Key)
	}
	if quest.Required && trigger != questEnterOnAccept || !quest.Required && quest.AutoAccept &&
		trigger == questEnterOnAccept && quest.restrictsActivity() {
		return fmt.Errorf("quest %q cannot apply these entry rules on registration", quest.Key)
	}
	switch trigger {
	case questEnterOnAccept, questEnterManual:
		if quest.Entry == nil || quest.Entry.Location == nil {
			return nil
		}
	case questEnterInteract:
		at := quest.Entry.Location
		if at == nil || !keys.Valid(at.Interaction, 64) || at.Radius < 1 || at.Radius > 5000 || at.Mode == quest.RoomVariant {
			break
		}
		layout := layouts[at.Mode]
		if layout == nil || quest.RoomVariant == "" && (quest.LockTravel && at.Mode != quest.Steps[0].Mode ||
			quest.Area != nil && at.Mode != quest.Area.Mode) {
			break
		}
		point := exploration.Point{X: at.Position.X, Z: at.Position.Z}
		if layout.Spatial != nil {
			if layout.Spatial.Bounds.Contains(spatial.Point(at.Position)) {
				return nil
			}
		} else if at.Position.Y == 0 && layout.Walkable(point) &&
			(quest.Area == nil || quest.RoomVariant != "" || quest.Area.Mode == at.Mode && quest.Area.Bounds.Contains(point)) {
			return nil
		}
	}
	return fmt.Errorf("quest %q has invalid entry rules", quest.Key)
}

func (quest QuestDefinition) checkInteraction(member RoomObservation, key string) error {
	at := quest.Entry.Location
	if !member.HasActor || combat.ReadView(member.Actor).GetHealth() <= 0 || member.Mode != at.Mode || key != at.Interaction {
		return errQuestEntry
	}
	dx, dy, dz := int64(member.Actor.X)-int64(at.Position.X), int64(member.Actor.Y)-int64(at.Position.Y), int64(member.Actor.Z)-int64(at.Position.Z)
	radius := int64(at.Radius)
	if !absWithin(dx, radius) || !absWithin(dy, radius) || !absWithin(dz, radius) || dx*dx+dy*dy+dz*dz > radius*radius {
		return errQuestEntry
	}
	return nil
}
