package game

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/httpapi/httpjson"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type MainWorld struct {
	ID           string                  `json:"world_id"`
	Mode         string                  `json:"mode"`
	SafeMap      string                  `json:"safe_map"`
	SafePosition worlds.PersonalPosition `json:"safe_position"`
	RevivalMap   string                  `json:"revival_map,omitempty"`
	RevivalPoint string                  `json:"revival_point,omitempty"`
}

type worldStateRows interface {
	worldStateReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

const ownerSafePointJoin = ` JOIN player_world_safe_points safe ON safe.world_id=w.id AND safe.account_id=w.owner_id`

const mainWorlds = `SELECT w.id,w.mode_key,safe.map_key,safe.x,safe.y,safe.z,
	COALESCE(beacon.map_key,''),COALESCE(beacon.point_key,'')
	FROM player_main_worlds home JOIN world_states w ON w.id=home.world_id` + ownerSafePointJoin + latestBeaconJoin + ` WHERE w.owner_id=$1`

func scanMainWorld(row interface{ Scan(...any) error }) (MainWorld, error) {
	var world MainWorld
	err := row.Scan(&world.ID, &world.Mode, &world.SafeMap, &world.SafePosition.X, &world.SafePosition.Y, &world.SafePosition.Z, &world.RevivalMap, &world.RevivalPoint)
	return world, err
}

func readMainWorld(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account, world string) (MainWorld, error) {
	if world == "" {
		return MainWorld{}, sql.ErrNoRows
	}
	return scanMainWorld(db.QueryRowContext(ctx, mainWorlds+` AND w.id=$2`, account, world))
}

func unlockMainWorld(ctx context.Context, tx *sql.Tx, account, mode string, spawn worlds.PersonalPosition) (worlds.Snapshot, error) {
	world, err := worlds.OpenTx(ctx, tx, account, mode, true, []byte("{}"))
	if err != nil {
		return worlds.Snapshot{}, worlds.StateError(err)
	}
	result, err := tx.ExecContext(ctx, `INSERT INTO player_main_worlds (world_id) VALUES ($1) ON CONFLICT DO NOTHING`, world.ID)
	if err != nil {
		return worlds.Snapshot{}, err
	}
	added, err := result.RowsAffected()
	if err == nil && added != 0 {
		err = worlds.ConfigureVisitUnlockTx(ctx, tx, world.ID, account, worlds.FriendsMayRequest)
	}
	if err == nil {
		_, err = tx.ExecContext(ctx, `INSERT INTO player_world_safe_points (world_id,account_id,map_key,x,y,z)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, world.ID, account, mode, spawn.X, spawn.Y, spawn.Z)
	}
	return world, err
}

func writeWorldSafePoint(ctx context.Context, tx *sql.Tx, world, account, mode string, point worlds.PersonalPosition) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_world_safe_points (world_id,account_id,map_key,x,y,z)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (world_id,account_id) DO UPDATE SET
		map_key=EXCLUDED.map_key,x=EXCLUDED.x,y=EXCLUDED.y,z=EXCLUDED.z
		WHERE (player_world_safe_points.map_key,player_world_safe_points.x,player_world_safe_points.y,player_world_safe_points.z)
		IS DISTINCT FROM (EXCLUDED.map_key,EXCLUDED.x,EXCLUDED.y,EXCLUDED.z)`, world, account, mode, point.X, point.Y, point.Z)
	return err
}

func (s *Service) worldLandingClear(ctx context.Context, db worldStateReader, world, mode string, point worlds.PersonalPosition) (bool, error) {
	layout := s.layouts[mode]
	if layout == nil || layout.Dungeon != nil || layout.AccidentAt(spatial.Point(point)) != "" {
		return false, nil
	}
	if layout.Spatial != nil {
		var opened map[string]bool
		if layout.HasSpatialDoors() {
			var err error
			opened, err = readOpenMechanisms(ctx, db, world, mode)
			if err != nil {
				return false, err
			}
		}
		return layout.SpatialLandingClear(spatial.Point(point), opened), nil
	}
	catalog, err := layout.CollisionCatalog()
	if err != nil {
		return false, err
	}
	var opened map[string]bool
	if catalog.HasPuzzleDoors() {
		opened, err = readOpenMechanisms(ctx, db, world, mode)
		if err != nil {
			return false, err
		}
	}
	return point.Y == 0 && catalog.WalkableWithDoors(0, exploration.Point{X: point.X, Z: point.Z}, opened), nil
}

func (s *Service) inMainWorldMap(root, mode string) bool {
	layout := s.layouts[mode]
	return layout != nil && !layout.Home && layout.Dungeon == nil && (mode == root || layout.Parent == root)
}

func (s *Service) safeWorldLanding(ctx context.Context, db worldStateReader, world MainWorld) (QuestLanding, error) {
	if landing, clear, err := s.savedWorldLanding(ctx, db, world); err != nil || clear {
		return landing, err
	}
	if s.inMainWorldMap(world.Mode, world.RevivalMap) {
		if point, found := s.layouts[world.RevivalMap].Revival(world.RevivalPoint); found {
			position := worlds.PersonalPosition(point.SpatialPoint())
			clear, err := s.worldLandingClear(ctx, db, world.ID, world.RevivalMap, position)
			if err != nil || clear {
				return QuestLanding{Mode: world.RevivalMap, Position: position}, err
			}
		}
	}
	if layout := s.layouts[world.Mode]; layout != nil {
		return QuestLanding{Mode: world.Mode, Position: mapStart(layout)}, nil
	}
	return QuestLanding{}, postgres.ErrNotFound
}

func (s *Service) savedWorldLanding(ctx context.Context, db worldStateReader, world MainWorld) (QuestLanding, bool, error) {
	if !s.inMainWorldMap(world.Mode, world.SafeMap) {
		return QuestLanding{}, false, nil
	}
	clear, err := s.worldLandingClear(ctx, db, world.ID, world.SafeMap, world.SafePosition)
	return QuestLanding{Mode: world.SafeMap, Position: world.SafePosition}, clear, err
}

func (s *Service) personalSafeLanding(ctx context.Context, db worldStateRows, world, owner, account string) (QuestLanding, error) {
	home, err := readMainWorld(ctx, db, owner, world)
	if err != nil {
		return QuestLanding{}, err
	}
	if account != owner {
		home.SafeMap, home.SafePosition = "", worlds.PersonalPosition{}
		err := db.QueryRowContext(ctx, `SELECT map_key,x,y,z FROM player_world_safe_points WHERE world_id=$1 AND account_id=$2`,
			world, account).Scan(&home.SafeMap, &home.SafePosition.X, &home.SafePosition.Y, &home.SafePosition.Z)
		if err != nil && !postgres.IsMissing(err) {
			return QuestLanding{}, err
		}
	}
	if landing, clear, err := s.savedWorldLanding(ctx, db, home); err != nil || clear {
		return landing, err
	}
	target, err := s.worldRevivalDestination(ctx, db, account, owner, home)
	if errors.Is(err, postgres.ErrNotFound) && s.layouts[home.Mode] != nil {
		return QuestLanding{Mode: home.Mode, Position: mapStart(s.layouts[home.Mode])}, nil
	}
	if err != nil {
		return QuestLanding{}, err
	}
	return QuestLanding{Mode: target.mapKey, Position: worlds.PersonalPosition(target.point.SpatialPoint())}, nil
}

func (s *Service) RecoverPersonalLanding(ctx context.Context, world, owner, account string) (string, *worlds.PersonalPosition, error) {
	landing, err := s.personalSafeLanding(ctx, s.Store.DB(), world, owner, account)
	if postgres.IsMissing(err) {
		return "", nil, nil
	}
	if err != nil {
		return "", nil, err
	}
	return landing.Mode, &landing.Position, nil
}

func mapStart(layout *exploration.Layout) worlds.PersonalPosition {
	return worlds.PersonalPosition(layout.StartPosition())
}

func (s *Service) registerMainWorlds(routes PlayerRoutes) {
	routes.Protect("GET /v1/player-save/worlds", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		rows, err := s.Store.DB().QueryContext(r.Context(), mainWorlds+` ORDER BY w.mode_key`, user.ID)
		if err != nil {
			return err
		}
		defer rows.Close()
		items := make([]MainWorld, 0)
		for rows.Next() {
			world, err := scanMainWorld(rows)
			if err != nil {
				return err
			}
			items = append(items, world)
		}
		return httpjson.OK(w, items, rows.Err())
	})
	routes.Protect("POST /v1/player-save/worlds/{world}/enter", func(w http.ResponseWriter, r *http.Request, user identity.Identity) error {
		var input struct {
			Character string `json:"character_id"`
		}
		if err := httpjson.Read(w, r, &input); err != nil || !keys.Valid(input.Character, 64) || !keys.Valid(r.PathValue("world"), 64) {
			return httpjson.ErrInvalid
		}
		if s.OpenOwnedWorld == nil {
			return postgres.ErrNotFound
		}
		world, err := readMainWorld(r.Context(), s.Store.DB(), user.ID, r.PathValue("world"))
		if postgres.IsMissing(err) {
			return postgres.ErrNotFound
		}
		if err != nil {
			return err
		}
		owned, err := characters.ReadOwned(r.Context(), s.Store.DB(), user.ID, input.Character)
		if err != nil {
			return err
		}
		principal, err := s.formationPrincipal(r.Context(), user.ID, owned.ID, world.Mode, true)
		if err != nil {
			return err
		}
		grant, err := s.OpenOwnedWorld(r.Context(), user, principal, world.Mode)
		return httpjson.OK(w, grant, err)
	})
}
