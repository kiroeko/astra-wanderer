package scene

import (
	"context"
	"database/sql"
	"errors"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// Landing is a map and position selected by a gameplay transition.
type Landing struct {
	Mode     string                  `json:"mode"`
	Position worlds.PersonalPosition `json:"position"`
}

func (landing Landing) Valid(layouts map[string]*exploration.Layout) bool {
	layout := layouts[landing.Mode]
	return layout != nil && !layout.Home && layout.Dungeon == nil && layout.ValidDungeonPosition(spatial.Point(landing.Position))
}

type MainWorld struct {
	ID           string                  `json:"world_id"`
	Mode         string                  `json:"mode"`
	SafeMap      string                  `json:"safe_map"`
	SafePosition worlds.PersonalPosition `json:"safe_position"`
	RevivalMap   string                  `json:"revival_map,omitempty"`
	RevivalPoint string                  `json:"revival_point,omitempty"`
}

type Reader interface {
	worlds.StateReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type Maps map[string]*exploration.Layout

const ownerSafePointJoin = ` JOIN player_world_safe_points safe ON safe.world_id=w.id AND safe.account_id=w.owner_id`

const mainWorlds = `SELECT w.id,w.mode_key,safe.map_key,safe.x,safe.y,safe.z,
	COALESCE(beacon.map_key,''),COALESCE(beacon.point_key,'')
	FROM player_main_worlds home JOIN world_states w ON w.id=home.world_id` + ownerSafePointJoin + LatestOwnerBeaconJoin + ` WHERE w.owner_id=$1`

func scanMainWorld(row interface{ Scan(...any) error }) (MainWorld, error) {
	var world MainWorld
	err := row.Scan(&world.ID, &world.Mode, &world.SafeMap, &world.SafePosition.X, &world.SafePosition.Y, &world.SafePosition.Z, &world.RevivalMap, &world.RevivalPoint)
	return world, err
}

func ReadMainWorld(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, account, world string) (MainWorld, error) {
	if world == "" {
		return MainWorld{}, sql.ErrNoRows
	}
	return scanMainWorld(db.QueryRowContext(ctx, mainWorlds+` AND w.id=$2`, account, world))
}

func UnlockMainWorldTx(ctx context.Context, tx *sql.Tx, account, mode string, spawn worlds.PersonalPosition) (worlds.Snapshot, error) {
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

func WriteSafePointTx(ctx context.Context, tx *sql.Tx, world, account, mode string, point worlds.PersonalPosition) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_world_safe_points (world_id,account_id,map_key,x,y,z)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (world_id,account_id) DO UPDATE SET
		map_key=EXCLUDED.map_key,x=EXCLUDED.x,y=EXCLUDED.y,z=EXCLUDED.z
		WHERE (player_world_safe_points.map_key,player_world_safe_points.x,player_world_safe_points.y,player_world_safe_points.z)
		IS DISTINCT FROM (EXCLUDED.map_key,EXCLUDED.x,EXCLUDED.y,EXCLUDED.z)`, world, account, mode, point.X, point.Y, point.Z)
	return err
}

func (maps Maps) LandingClear(ctx context.Context, db worlds.StateReader, world, mode string, point worlds.PersonalPosition) (bool, error) {
	layout := maps[mode]
	if layout == nil || layout.Dungeon != nil || layout.AccidentAt(spatial.Point(point)) != "" {
		return false, nil
	}
	if layout.Spatial != nil {
		var opened map[string]bool
		if layout.HasSpatialDoors() {
			var err error
			opened, err = exploration.ReadOpenMechanisms(ctx, db, world, mode)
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
		opened, err = exploration.ReadOpenMechanisms(ctx, db, world, mode)
		if err != nil {
			return false, err
		}
	}
	return point.Y == 0 && catalog.WalkableWithDoors(0, exploration.Point{X: point.X, Z: point.Z}, opened), nil
}

func (maps Maps) MainWorldRoot(mode string) string {
	layout := maps[mode]
	if layout == nil || layout.Home || layout.Dungeon != nil {
		return ""
	}
	return layout.RootMap()
}

func (maps Maps) InMainWorld(root, mode string) bool {
	return root != "" && maps.MainWorldRoot(mode) == root
}

func (maps Maps) SafeWorldLanding(ctx context.Context, db worlds.StateReader, world MainWorld) (Landing, error) {
	if landing, clear, err := maps.savedWorldLanding(ctx, db, world); err != nil || clear {
		return landing, err
	}
	if maps.InMainWorld(world.Mode, world.RevivalMap) {
		if point, found := maps[world.RevivalMap].Revival(world.RevivalPoint); found {
			position := worlds.PersonalPosition(point.SpatialPoint())
			clear, err := maps.LandingClear(ctx, db, world.ID, world.RevivalMap, position)
			if err != nil || clear {
				return Landing{Mode: world.RevivalMap, Position: position}, err
			}
		}
	}
	if layout := maps[world.Mode]; layout != nil {
		return Landing{Mode: world.Mode, Position: MapStart(layout)}, nil
	}
	return Landing{}, postgres.ErrNotFound
}

func (maps Maps) savedWorldLanding(ctx context.Context, db worlds.StateReader, world MainWorld) (Landing, bool, error) {
	if !maps.InMainWorld(world.Mode, world.SafeMap) {
		return Landing{}, false, nil
	}
	clear, err := maps.LandingClear(ctx, db, world.ID, world.SafeMap, world.SafePosition)
	return Landing{Mode: world.SafeMap, Position: world.SafePosition}, clear, err
}

func (maps Maps) PersonalSafeLanding(ctx context.Context, db Reader, world, owner, account string) (Landing, error) {
	home, err := ReadMainWorld(ctx, db, owner, world)
	if err != nil {
		return Landing{}, err
	}
	if account != owner {
		home.SafeMap, home.SafePosition = "", worlds.PersonalPosition{}
		err := db.QueryRowContext(ctx, `SELECT map_key,x,y,z FROM player_world_safe_points WHERE world_id=$1 AND account_id=$2`,
			world, account).Scan(&home.SafeMap, &home.SafePosition.X, &home.SafePosition.Y, &home.SafePosition.Z)
		if err != nil && !postgres.IsMissing(err) {
			return Landing{}, err
		}
	}
	if landing, clear, err := maps.savedWorldLanding(ctx, db, home); err != nil || clear {
		return landing, err
	}
	target, err := maps.WorldBeacon(ctx, db, account, owner, home)
	if errors.Is(err, postgres.ErrNotFound) && maps[home.Mode] != nil {
		return Landing{Mode: home.Mode, Position: MapStart(maps[home.Mode])}, nil
	}
	if err != nil {
		return Landing{}, err
	}
	return Landing{Mode: target.Mode, Position: worlds.PersonalPosition(target.Point.SpatialPoint())}, nil
}

func ReadMainWorldByMode(ctx context.Context, db worlds.StateReader, account, mode string) (MainWorld, error) {
	return scanMainWorld(db.QueryRowContext(ctx, mainWorlds+` AND w.mode_key=$2`, account, mode))
}

func ListMainWorlds(ctx context.Context, db Reader, account string) ([]MainWorld, error) {
	rows, err := db.QueryContext(ctx, mainWorlds+` ORDER BY w.mode_key`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]MainWorld, 0)
	for rows.Next() {
		world, err := scanMainWorld(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, world)
	}
	return items, rows.Err()
}

func MapStart(layout *exploration.Layout) worlds.PersonalPosition {
	return worlds.PersonalPosition(layout.StartPosition())
}
