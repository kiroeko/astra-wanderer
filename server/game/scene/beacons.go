package scene

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

type BeaconLanding struct {
	Mode  string
	Point exploration.RevivalPoint
}

// The displayed beacon belongs to the owner of the save being read.
const LatestOwnerBeaconJoin = ` LEFT JOIN LATERAL (
	SELECT map_key,point_key FROM player_revival_visits r WHERE r.world_id=w.id AND r.account_id=w.owner_id
	ORDER BY visited_at DESC,map_key,point_key LIMIT 1
) beacon ON TRUE`

type BeaconVisit struct {
	Map       string    `json:"map"`
	Point     string    `json:"point"`
	VisitedAt time.Time `json:"visited_at"`
}

func (maps Maps) RecordBeaconVisitTx(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey string, visit combat.BeaconVisit, occurred time.Time) error {
	layout := maps[mapKey]
	if layout == nil || layout.Home {
		return nil
	}
	point, found := layout.Revival(visit.Point)
	if !found {
		return nil
	}
	unlocks, err := exploration.ReadRevivalUnlocks(world.Data)
	if err != nil {
		return err
	}
	if !point.Automatic && (!point.Unlocked(unlocks[mapKey]) || occurred.Before(unlocks[mapKey][point.Key])) {
		return nil
	}
	var account, root string
	err = tx.QueryRowContext(ctx, `SELECT c.account_id, w.mode_key FROM player_main_worlds home
		JOIN world_states w ON w.id=home.world_id
		JOIN characters c ON c.id=$2 JOIN accounts a ON a.id=c.account_id
		WHERE home.world_id=$1 AND a.deletion_requested_at IS NULL`, world.ID, visit.Principal).Scan(&account, &root)
	if postgres.IsMissing(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !maps.InMainWorld(root, mapKey) {
		return nil
	}
	return RecordBeaconUseTx(ctx, tx, world.ID, account, BeaconVisit{Map: mapKey, Point: point.Key, VisitedAt: occurred})
}

// A replayed delivery cannot replace a more recent observation.
func RecordBeaconUseTx(ctx context.Context, tx *sql.Tx, world, account string, visit BeaconVisit) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_revival_visits AS r (world_id,account_id,map_key,point_key,visited_at)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (world_id,account_id,map_key,point_key) DO UPDATE
		SET visited_at=EXCLUDED.visited_at WHERE r.visited_at<EXCLUDED.visited_at`,
		world, account, visit.Map, visit.Point, visit.VisitedAt.UTC().Truncate(time.Microsecond))
	return err
}

func (maps Maps) WorldBeacon(ctx context.Context, tx Reader, account, owner string, world MainWorld) (BeaconLanding, error) {
	saved, err := worlds.ReadPersonal(ctx, tx, world.ID)
	if err != nil {
		return BeaconLanding{}, err
	}
	unlocks, err := exploration.ReadRevivalUnlocks(saved.Data)
	if err != nil {
		return BeaconLanding{}, err
	}
	type beaconKey struct{ mode, point string }
	var visits []beaconKey
	rows, err := tx.QueryContext(ctx, `SELECT map_key,point_key FROM player_revival_visits
		WHERE world_id=$1 AND account_id=$2 ORDER BY visited_at DESC,map_key,point_key`, world.ID, account)
	if err != nil {
		return BeaconLanding{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var key beaconKey
		if err := rows.Scan(&key.mode, &key.point); err != nil {
			return BeaconLanding{}, err
		}
		visits = append(visits, key)
	}
	if err := rows.Err(); err != nil {
		return BeaconLanding{}, err
	}
	if err := rows.Close(); err != nil {
		return BeaconLanding{}, err
	}
	if account != owner {
		var latest beaconKey
		var unlockedAt time.Time
		for mode, points := range unlocks {
			for point, at := range points {
				if at.After(unlockedAt) || at.Equal(unlockedAt) && (mode < latest.mode || mode == latest.mode && point < latest.point) {
					latest, unlockedAt = beaconKey{mode, point}, at
				}
			}
		}
		if latest.mode != "" {
			visits = append(visits, latest)
		}
	}
	if start := maps[world.Mode]; start != nil {
		if point, found := start.StartingBeacon(); found {
			visits = append(visits, beaconKey{world.Mode, point.Key})
		}
	}
	for _, key := range visits {
		if !maps.InMainWorld(world.Mode, key.mode) {
			continue
		}
		point, found := maps[key.mode].Revival(key.point)
		if !found || !point.Unlocked(unlocks[key.mode]) {
			continue
		}
		clear, err := maps.LandingClear(ctx, tx, world.ID, key.mode, worlds.PersonalPosition(point.SpatialPoint()))
		if err != nil {
			return BeaconLanding{}, err
		}
		if clear {
			return BeaconLanding{Mode: key.mode, Point: point}, nil
		}
	}
	return BeaconLanding{}, postgres.ErrNotFound
}
