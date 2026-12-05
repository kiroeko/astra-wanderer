package game

import (
	"context"

	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func (s *Service) SetEnabledHomeModes(modes []string) {
	s.enabledHomes = make(map[string]bool)
	for _, mode := range modes {
		if layout := s.layouts[mode]; layout != nil && layout.Home {
			s.enabledHomes[mode] = true
		}
	}
}

func (s *Service) homeLandingAt(ctx context.Context, db worldStateReader, world, owner, mode string, character string) (scene.Landing, error) {
	if !s.enabledHomes[mode] {
		return scene.Landing{}, postgres.ErrNotFound
	}
	var id string
	if err := db.QueryRowContext(ctx, `SELECT h.world_id FROM player_home_worlds h JOIN world_states w ON w.id=h.world_id
		WHERE h.world_id=$1 AND w.owner_id=$2 AND w.mode_key=$3`, world, owner, mode).Scan(&id); err != nil {
		return scene.Landing{}, err
	}
	spawn := scene.MapStart(s.layouts[mode])
	if character != "" {
		var last worlds.PersonalPosition
		err := db.QueryRowContext(ctx, `SELECT x,y,z FROM personal_world_positions WHERE world_id=$1 AND mode_key=$2 AND character_id=$3`,
			world, mode, character).Scan(&last.X, &last.Y, &last.Z)
		if err == nil {
			clear, err := s.landings().LandingClear(ctx, db, world, mode, last)
			if err != nil {
				return scene.Landing{}, err
			}
			if clear {
				spawn = last
			}
		} else if !postgres.IsMissing(err) {
			return scene.Landing{}, err
		}
	}
	return scene.Landing{Mode: mode, Position: spawn}, nil
}
