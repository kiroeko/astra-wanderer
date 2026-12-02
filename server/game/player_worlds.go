package game

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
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
	SafePosition worlds.PersonalPosition `json:"safe_position"`
	RevivalMap   string                  `json:"revival_map,omitempty"`
	RevivalPoint string                  `json:"revival_point,omitempty"`
}

const mainWorlds = `SELECT w.id,w.mode_key,home.safe_x,home.safe_y,home.safe_z,
	COALESCE(beacon.map_key,''),COALESCE(beacon.point_key,'')
	FROM player_main_worlds home JOIN world_states w ON w.id=home.world_id` + latestBeaconJoin + ` WHERE w.owner_id=$1`

func scanMainWorld(row interface{ Scan(...any) error }) (MainWorld, error) {
	var world MainWorld
	err := row.Scan(&world.ID, &world.Mode, &world.SafePosition.X, &world.SafePosition.Y, &world.SafePosition.Z, &world.RevivalMap, &world.RevivalPoint)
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
	_, err = tx.ExecContext(ctx, `INSERT INTO player_main_worlds (world_id,safe_x,safe_y,safe_z)
		VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, world.ID, spawn.X, spawn.Y, spawn.Z)
	return world, err
}

func mapStart(layout *exploration.Layout) worlds.PersonalPosition {
	if layout.Spatial != nil {
		return worlds.PersonalPosition(layout.Spatial.Camp)
	}
	start := layout.Camp
	if layout.PlayerStart != nil {
		start = *layout.PlayerStart
	}
	return worlds.PersonalPosition{X: start.X, Z: start.Z}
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
