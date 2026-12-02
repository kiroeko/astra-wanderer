package game

import (
	"context"
	"net/http"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

var errQuestLocked = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "quest_locked",
	Message: "the quest prerequisites have not been met"}

type QuestRequirements struct {
	MinPlayerLevel int           `json:"min_player_level,omitempty"`
	Regions        []QuestRegion `json:"regions,omitempty"`
}

// A world key checks the permanent world's unlock. A map and gate add a
// requirement for an opened region gate in that same saved world.
type QuestRegion struct {
	World string `json:"world"`
	Map   string `json:"map,omitempty"`
	Gate  string `json:"gate,omitempty"`
}

func (r QuestRequirements) valid() bool {
	if r.MinPlayerLevel < 0 || r.MinPlayerLevel > maxPlayerLevel || len(r.Regions) > 32 ||
		r.MinPlayerLevel == 0 && len(r.Regions) == 0 {
		return false
	}
	seen := make(map[QuestRegion]bool, len(r.Regions))
	for _, region := range r.Regions {
		if seen[region] || !keys.Valid(region.World, 64) ||
			(region.Map != "" || region.Gate != "") && (!keys.Valid(region.Map, 64) || !keys.Valid(region.Gate, 64)) {
			return false
		}
		seen[region] = true
	}
	return true
}

func (r QuestRequirements) met(ctx context.Context, db questRowReader, account string, level int) (bool, error) {
	if level < r.MinPlayerLevel {
		return false, nil
	}
	for _, region := range r.Regions {
		var state []byte
		err := db.QueryRowContext(ctx, `SELECT w.state_data FROM player_main_worlds h
			JOIN world_states w ON w.id=h.world_id WHERE w.owner_id=$1 AND w.mode_key=$2`,
			account, region.World).Scan(&state)
		if postgres.IsMissing(err) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if region.Gate != "" {
			open, err := exploration.ActiveWorldObjects(state, region.Map)
			if err != nil || !slices.Contains(open, region.Gate) {
				return false, err
			}
		}
	}
	return true, nil
}

func (s *Service) requireQuestUnlock(ctx context.Context, db questRowReader, account string, quest QuestDefinition) error {
	affinity, err := s.questAffinityMet(ctx, db, account, quest.Key)
	if err != nil {
		return err
	}
	if !affinity {
		return errQuestLocked
	}
	if quest.Requirements == nil {
		return nil
	}
	var experience int64
	var unlocked int
	if err := db.QueryRowContext(ctx, `SELECT player_experience,unlocked_world_level FROM player_saves WHERE account_id=$1`,
		account).Scan(&experience, &unlocked); err != nil {
		return err
	}
	met, err := quest.Requirements.met(ctx, db, account, s.progression.playerLevel(experience, unlocked))
	if err == nil && !met {
		return errQuestLocked
	}
	return err
}
