package game

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type archivedHomeFurniture struct {
	FurniturePlacement
	Map string `json:"map"`
}

func validArchivedHomeFurniture(start PlayerStart, world accountWorldExport) bool {
	type site struct {
		Map      string
		Position exploration.Point
	}
	sites := make(map[site]bool, len(world.Furniture))
	ids := make(map[[2]string]bool, len(world.Furniture))
	counts := make(map[string]int)
	for _, item := range world.Furniture {
		coordinates := site{item.Map, item.Position}
		id := [2]string{item.Map, item.ID}
		counts[item.Map]++
		if !world.Home || !start.homes[world.Mode] || item.Map != world.Mode || !keys.Valid(item.ID, 64) || !keys.Valid(item.Item, 64) ||
			item.Heading < 0 || item.Heading >= 360 || counts[item.Map] > exploration.MaxHomeFurniture || sites[coordinates] || ids[id] {
			return false
		}
		sites[coordinates], ids[id] = true, true
	}
	return true
}

func restoreHomeFurniture(ctx context.Context, tx *sql.Tx, world string, saved []archivedHomeFurniture) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM home_furniture WHERE world_id=$1 AND visit_handle IS NULL`, world); err != nil {
		return err
	}
	for _, item := range saved {
		if _, err := tx.ExecContext(ctx, `INSERT INTO home_furniture(world_id,map_key,id,item_key,x,z,heading)
			VALUES($1,$2,$3,$4,$5,$6,$7)`, world, item.Map, item.ID, item.Item, item.Position.X, item.Position.Z, item.Heading); err != nil {
			return err
		}
	}
	return nil
}
