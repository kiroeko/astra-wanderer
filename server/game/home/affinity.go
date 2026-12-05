package home

import (
	"context"
	"database/sql"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/httpapi"
)

var ErrAffinityDeviceCooldown = &httpapi.HTTPError{Status: http.StatusConflict, Code: "affinity_device_cooldown",
	Message: "this affinity device is cooling down"}

func UseAffinityDeviceTx(ctx context.Context, tx *sql.Tx, account, world, mode, key string, cooldown uint32) error {
	if cooldown == 0 {
		return nil
	}
	claimed, err := tx.ExecContext(ctx, `INSERT INTO player_affinity_device_use (account_id,world_id,map_key,device_key,next_at)
		VALUES ($1,$2,$3,$4,clock_timestamp()+$5::double precision*interval '1 second')
		ON CONFLICT(account_id,world_id,map_key,device_key) DO UPDATE SET next_at=EXCLUDED.next_at
		WHERE player_affinity_device_use.next_at<=clock_timestamp()`, account, world, mode, key, cooldown)
	if err != nil {
		return err
	}
	count, err := claimed.RowsAffected()
	if err == nil && count == 0 {
		return ErrAffinityDeviceCooldown
	}
	return err
}
