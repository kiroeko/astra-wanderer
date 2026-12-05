package home

import (
	"context"
	"database/sql"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type ArchivedFurniture struct {
	Placement
	Map string `json:"map"`
}

func ValidArchive(items []ArchivedFurniture, mode string, enabled bool) bool {
	type site struct {
		Map      string
		Position exploration.Point
	}
	sites := make(map[site]bool, len(items))
	ids := make(map[[2]string]bool, len(items))
	counts := make(map[string]int)
	for _, item := range items {
		coordinates := site{item.Map, item.Position}
		id := [2]string{item.Map, item.ID}
		counts[item.Map]++
		if !enabled || item.Map != mode || !keys.Valid(item.ID, 64) || !keys.Valid(item.Item, 64) ||
			item.Heading < 0 || item.Heading >= 360 || counts[item.Map] > exploration.MaxHomeFurniture || sites[coordinates] || ids[id] {
			return false
		}
		sites[coordinates], ids[id] = true, true
	}
	return true
}

func ImportTx(ctx context.Context, tx *sql.Tx, world string, saved []ArchivedFurniture) error {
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
