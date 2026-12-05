package roles

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/equipment"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

const MaxConstellations = 6

type Growth struct {
	Refinement            int                         `json:"constellation_rank,omitempty"`
	DuplicateAcquisitions int64                       `json:"duplicate_acquisitions,omitempty"`
	Equipment             map[string]string           `json:"equipment,omitempty"`
	Owned                 map[string]assets.Equipment `json:"-"`
	SkillLevels           map[string]int              `json:"skill_levels,omitempty"`
}

func (g Growth) CopiesReceived() int64 { return 1 + g.DuplicateAcquisitions }

type Save struct {
	Level        *int                               `json:"level"`
	Attributes   combat.FighterAttributes           `json:"attributes"`
	Positions    map[string]netcode.SpatialPosition `json:"positions"`
	Experience   int64                              `json:"experience"`
	Breakthrough int                                `json:"breakthrough"`
	Growth       Growth                             `json:"growth"`
}

func (s Save) CurrentLevel() int {
	if s.Level != nil {
		return *s.Level
	}
	return 1
}

func (s Save) Progress() leveling.Progress {
	return leveling.Progress{Level: s.CurrentLevel(), Breakthrough: s.Breakthrough, Experience: s.Experience}
}

func Read(character characters.Profile) (Save, error) {
	return Decode(character.Save.Data)
}

// Only the fields used by gameplay are decoded. Writers retain the original
// JSON and replace the fields owned by the operation.
func Decode(data json.RawMessage) (Save, error) {
	var saved Save
	if err := json.Unmarshal(data, &saved); err != nil {
		return Save{}, err
	}
	progress := saved.Progress()
	if !progress.Valid(progress.Limit()) || progress.Level < progress.Breakthrough*leveling.LevelStep {
		return Save{}, errors.New("invalid character level or experience")
	}
	growth := saved.Growth
	if growth.DuplicateAcquisitions < 0 || growth.DuplicateAcquisitions >= math.MaxInt64 || growth.Refinement < 0 ||
		growth.Refinement > MaxConstellations || int64(growth.Refinement) > growth.DuplicateAcquisitions {
		return Save{}, errors.New("invalid character duplicate acquisitions or constellation rank")
	}
	if err := growth.validateEquipment(); err != nil {
		return Save{}, err
	}
	for key, level := range growth.SkillLevels {
		if !keys.Valid(key, 64) || level < 2 || level > MaxSkillLevel {
			return Save{}, errors.New("invalid saved skill level")
		}
	}
	if err := (combat.PlayerProfile{Attributes: saved.Attributes}).Validate(); err != nil {
		return Save{}, err
	}
	return saved, nil
}
func (g Growth) validateEquipment() error {
	seen := make(map[string]bool, len(g.Equipment))
	for slot, id := range g.Equipment {
		if !equipment.IsSlot(slot) || !keys.Valid(id, 64) || seen[id] {
			return errors.New("character equipment references an invalid or repeated instance")
		}
		seen[id] = true
	}
	return nil
}

func WriteLevelsTx(ctx context.Context, tx *sql.Tx, character characters.Profile, state leveling.Progress) (characters.Profile, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return characters.Profile{}, err
	}
	document["level"] = json.RawMessage(fmt.Sprint(state.Level))
	document["experience"] = json.RawMessage(fmt.Sprint(state.Experience))
	document["breakthrough"] = json.RawMessage(fmt.Sprint(state.Breakthrough))
	data, err := json.Marshal(document)
	if err != nil {
		return characters.Profile{}, err
	}
	return characters.SaveLocked(ctx, tx, character.ID, data)
}

func WriteGrowthTx(ctx context.Context, tx *sql.Tx, character characters.Profile, growth Growth) (characters.Profile, error) {
	var document map[string]json.RawMessage
	if err := json.Unmarshal(character.Save.Data, &document); err != nil {
		return characters.Profile{}, err
	}
	encoded, err := json.Marshal(growth)
	if err != nil {
		return characters.Profile{}, err
	}
	document["growth"] = encoded
	data, err := json.Marshal(document)
	if err != nil {
		return characters.Profile{}, err
	}
	updated, err := characters.SaveLocked(ctx, tx, character.ID, data)
	if err == postgres.ErrInvalid {
		return characters.Profile{}, fmt.Errorf("encode growth save: %w", err)
	}
	return updated, err
}
