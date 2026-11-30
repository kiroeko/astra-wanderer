package characters

import (
	"encoding/json"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// Template is the public description and trusted starting save of a character.
type Template struct {
	Key                 string          `json:"key"`
	Name                string          `json:"name"`
	Initial             json.RawMessage `json:"-"`
	RequiresAcquisition bool            `json:"requires_acquisition,omitempty"`
}

func (t Template) Validate() error {
	if !keys.Valid(t.Key, 64) || strings.TrimSpace(t.Name) == "" || !keys.ValidDisplayName(t.Name) || !ValidSave(t.Initial) {
		return ErrInvalid
	}
	return nil
}
