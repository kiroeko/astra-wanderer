package quests

import (
	"fmt"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

const (
	EnterOnAccept = "on_accept"
	EnterManual   = "manual"
	EnterInteract = "interact"
)

var ErrEntry = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "quest_entry_unmet",
	Message: "the quest's entry requirements have not been met"}

type Entry struct {
	Trigger  string         `json:"trigger"`
	Location *EntryLocation `json:"location,omitempty"`
}

type EntryLocation struct {
	Mode        string                  `json:"mode"`
	Interaction string                  `json:"interaction_key"`
	Position    netcode.SpatialPosition `json:"position"`
	Radius      int32                   `json:"radius"`
}

func (quest Definition) EntryTrigger() string {
	if quest.Entry != nil {
		return quest.Entry.Trigger
	}
	if quest.Required {
		return EnterOnAccept
	}
	return EnterManual
}

func (quest Definition) AcceptsInLiveWorld() bool {
	return !quest.Required && quest.EntryTrigger() == EnterOnAccept && quest.RoomVariant == "" && quest.RestrictsActivity()
}

func (quest Definition) ValidateEntry(layouts map[string]*exploration.Layout) error {
	trigger := quest.EntryTrigger()
	if quest.Kind == "main" && !quest.Required && trigger != EnterInteract {
		return fmt.Errorf("main quest %q needs an interaction in its permanent world", quest.Key)
	}
	if quest.Required && trigger != EnterOnAccept || !quest.Required && quest.AutoAccept &&
		trigger == EnterOnAccept && quest.RestrictsActivity() {
		return fmt.Errorf("quest %q cannot apply these entry rules on registration", quest.Key)
	}
	switch trigger {
	case EnterOnAccept, EnterManual:
		if quest.Entry == nil || quest.Entry.Location == nil {
			return nil
		}
	case EnterInteract:
		at := quest.Entry.Location
		if at == nil || !keys.Valid(at.Interaction, 64) || at.Radius < 1 || at.Radius > 5000 || at.Mode == quest.RoomVariant {
			break
		}
		layout := layouts[at.Mode]
		if layout == nil || quest.RoomVariant == "" && (quest.LockTravel && at.Mode != quest.Steps[0].Mode ||
			quest.Area != nil && at.Mode != quest.Area.Mode) {
			break
		}
		if quest.validStepPoint(layout, spatial.Point(at.Position), at.Radius) {
			return nil
		}
	}
	return fmt.Errorf("quest %q has invalid entry rules", quest.Key)
}
