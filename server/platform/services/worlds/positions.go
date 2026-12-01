package worlds

import (
	"context"
	"database/sql"
)

// WritePersonalPosition records a position after the caller has authorized
// the seat or as part of initializing an owned world.
func WritePersonalPosition(ctx context.Context, writer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, world, character, mode string, point PersonalPosition) error {
	_, err := writer.ExecContext(ctx, `INSERT INTO personal_world_positions(world_id,character_id,mode_key,x,y,z)
		VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT(world_id,character_id,mode_key)
		DO UPDATE SET x=EXCLUDED.x,y=EXCLUDED.y,z=EXCLUDED.z
		WHERE (personal_world_positions.x,personal_world_positions.y,personal_world_positions.z)
			IS DISTINCT FROM (EXCLUDED.x,EXCLUDED.y,EXCLUDED.z)`, world, character, mode, point.X, point.Y, point.Z)
	return err
}
