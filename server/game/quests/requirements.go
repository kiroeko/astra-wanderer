package quests

import (
	"context"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"net/http"
)

var ErrLocked = &httpapi.HTTPError{Status: http.StatusForbidden, Code: "quest_locked",
	Message: "the quest prerequisites have not been met"}

type Requirements struct {
	MinPlayerLevel int      `json:"min_player_level,omitempty"`
	Regions        []Region `json:"regions,omitempty"`
}

// A world key checks the permanent world's unlock. A map and gate add a
// requirement for an opened region gate in that same saved world.
type Region struct {
	World string `json:"world"`
	Map   string `json:"map,omitempty"`
	Gate  string `json:"gate,omitempty"`
}

func (r Requirements) valid() bool {
	if r.MinPlayerLevel < 0 || r.MinPlayerLevel > progression.MaxPlayerLevel || len(r.Regions) > 32 ||
		r.MinPlayerLevel == 0 && len(r.Regions) == 0 {
		return false
	}
	seen := make(map[Region]bool, len(r.Regions))
	for _, region := range r.Regions {
		if seen[region] || !keys.Valid(region.World, 64) ||
			(region.Map != "" || region.Gate != "") && (!keys.Valid(region.Map, 64) || !keys.Valid(region.Gate, 64)) {
			return false
		}
		seen[region] = true
	}
	return true
}

func (r Requirements) Met(ctx context.Context, db RowReader, account string, level int) (bool, error) {
	if level < r.MinPlayerLevel {
		return false, nil
	}
	for _, region := range r.Regions {
		var unlocked bool
		err := db.QueryRowContext(ctx, `SELECT $4='' OR EXISTS(SELECT 1 FROM expedition_object_states o
			WHERE o.world_id=w.id AND o.map_key=$3 AND o.object_key=$4) FROM player_main_worlds h
			JOIN world_states w ON w.id=h.world_id WHERE w.owner_id=$1 AND w.mode_key=$2`,
			account, region.World, region.Map, region.Gate).Scan(&unlocked)
		if postgres.IsMissing(err) {
			return false, nil
		}
		if err != nil || !unlocked {
			return false, err
		}
	}
	return true, nil
}
