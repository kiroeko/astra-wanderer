package game

import (
	"encoding/json"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

// ValidateTemplate checks the fields read by the bundled modes. The original
// document, including mode-specific attributes and custom save data, is used at creation.
func ValidateTemplate(t backend.CharacterTemplate) error {
	if err := t.Validate(); err != nil {
		return err
	}
	var known struct {
		Level      *int                            `json:"level"`
		Experience int64                           `json:"experience"`
		Attributes combat.FighterAttributes        `json:"attributes"`
		Positions  map[string]combat.SpawnPosition `json:"positions"`
	}
	if err := json.Unmarshal(t.Initial, &known); err != nil || known.Level != nil && (*known.Level < 1 || *known.Level > 10_000) ||
		known.Experience < 0 || known.Experience > 1_000_000_000_000 {
		return errors.New("invalid initial level, experience, positions or combat attributes")
	}
	return (combat.PlayerProfile{Attributes: known.Attributes}).Validate()
}
