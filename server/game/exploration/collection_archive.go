package exploration

import (
	"context"
	"database/sql"
	"time"
)

type CollectionSnapshot struct {
	Map         string     `json:"map"`
	Node        string     `json:"node"`
	Generation  int64      `json:"generation"`
	AvailableAt *time.Time `json:"available_at"`
}

func ImportCollectionsTx(ctx context.Context, tx *sql.Tx, world string, saved []CollectionSnapshot) error {
	for _, node := range saved {
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_collection_states AS site
			(world_id,map_key,node_key,generation,available_at) VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (world_id,map_key,node_key) DO UPDATE SET generation=EXCLUDED.generation, available_at=EXCLUDED.available_at
			WHERE site.available_at IS NOT NULL AND EXCLUDED.available_at IS NOT NULL
			  AND (site.generation,site.available_at) < (EXCLUDED.generation,EXCLUDED.available_at)`,
			world, node.Map, node.Node, node.Generation, node.AvailableAt); err != nil {
			return err
		}
	}
	return nil
}
