package game

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// The displayed beacon belongs to the owner of the save being read.
const latestBeaconJoin = ` LEFT JOIN LATERAL (
	SELECT map_key,point_key FROM player_revival_visits r WHERE r.world_id=w.id AND r.account_id=w.owner_id
	ORDER BY visited_at DESC,map_key,point_key LIMIT 1
) beacon ON TRUE`

type worldBeaconVisit struct {
	Map       string    `json:"map"`
	Point     string    `json:"point"`
	VisitedAt time.Time `json:"visited_at"`
}

func (s *Service) recordBeaconVisit(ctx context.Context, tx *sql.Tx, world worlds.Snapshot, mapKey string, visit combat.BeaconVisit, occurred time.Time) error {
	layout := s.layouts[mapKey]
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
	if !s.inMainWorldMap(root, mapKey) {
		return nil
	}
	return upsertWorldBeacon(ctx, tx, world.ID, account, worldBeaconVisit{Map: mapKey, Point: point.Key, VisitedAt: occurred})
}

// A replayed delivery cannot replace a more recent observation.
func upsertWorldBeacon(ctx context.Context, tx *sql.Tx, world, account string, visit worldBeaconVisit) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO player_revival_visits AS r (world_id,account_id,map_key,point_key,visited_at)
		VALUES ($1,$2,$3,$4,$5) ON CONFLICT (world_id,account_id,map_key,point_key) DO UPDATE
		SET visited_at=EXCLUDED.visited_at WHERE r.visited_at<EXCLUDED.visited_at`,
		world, account, visit.Map, visit.Point, visit.VisitedAt.UTC().Truncate(time.Microsecond))
	return err
}
