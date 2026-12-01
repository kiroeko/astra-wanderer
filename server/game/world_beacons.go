package game

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

// The latest beacon is a projection of the world's per-map visits.
const latestBeaconJoin = ` LEFT JOIN LATERAL (
	SELECT map_key,point_key FROM player_revival_unlocks r WHERE r.world_id=w.id
	ORDER BY visited_at DESC,map_key,point_key LIMIT 1
) beacon ON TRUE`

type worldBeaconVisit struct {
	Map        string    `json:"map"`
	Point      string    `json:"point"`
	UnlockedAt time.Time `json:"unlocked_at"`
	VisitedAt  time.Time `json:"visited_at"`
}

func (s *Service) recordBeaconVisit(ctx context.Context, tx *sql.Tx, world, mapKey string, visit combat.BeaconVisit, occurred time.Time) error {
	layout := s.layouts[mapKey]
	if layout == nil {
		return nil
	}
	point, found := layout.Revival(visit.Point)
	if !found {
		return nil
	}
	var root string
	err := tx.QueryRowContext(ctx, `SELECT w.mode_key FROM player_main_worlds home JOIN world_states w ON w.id=home.world_id
		JOIN characters c ON c.account_id=w.owner_id JOIN accounts a ON a.id=c.account_id
		WHERE w.id=$1 AND c.id=$2 AND a.deletion_requested_at IS NULL AND w.retired_at IS NULL`, world, visit.Principal).Scan(&root)
	if postgres.IsMissing(err) || err == nil && mapKey != root && layout.Parent != root {
		return nil
	}
	if err != nil {
		return err
	}
	return touchWorldBeacon(ctx, tx, world, mapKey, point.Key, occurred, point.Automatic)
}

// The same world/map/point can be delivered more than once, including after
// a newer visit from another room. Original tick times decide recency.
func touchWorldBeacon(ctx context.Context, tx *sql.Tx, world, mapKey, point string, at time.Time, unlock bool) error {
	at = at.UTC().Truncate(time.Microsecond)
	if !unlock {
		_, err := tx.ExecContext(ctx, `UPDATE player_revival_unlocks SET visited_at=$4
			WHERE world_id=$1 AND map_key=$2 AND point_key=$3 AND unlocked_at<=$4 AND visited_at<$4`,
			world, mapKey, point, at)
		return err
	}
	return upsertWorldBeacon(ctx, tx, world, worldBeaconVisit{Map: mapKey, Point: point, UnlockedAt: at, VisitedAt: at})
}

func upsertWorldBeacon(ctx context.Context, tx *sql.Tx, world string, visit worldBeaconVisit) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_revival_unlocks AS r (world_id,map_key,point_key,unlocked_at,visited_at)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (world_id,map_key,point_key) DO UPDATE
		SET unlocked_at=LEAST(r.unlocked_at,EXCLUDED.unlocked_at),visited_at=GREATEST(r.visited_at,EXCLUDED.visited_at)
		WHERE r.unlocked_at>EXCLUDED.unlocked_at OR r.visited_at<EXCLUDED.visited_at`,
		world, visit.Map, visit.Point, visit.UnlockedAt, visit.VisitedAt)
	return err
}
