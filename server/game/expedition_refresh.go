package game

import (
	"context"
	"database/sql"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

type guardRefresh struct {
	Map        string    `json:"map"`
	Spawn      string    `json:"spawn"`
	DefeatedAt time.Time `json:"defeated_at"`
	ReadyAt    time.Time `json:"ready_at"`
}

func validGuardRefreshes(refreshes []guardRefresh, mode string, occurredAt time.Time) bool {
	seen := make(map[[2]string]bool, len(refreshes))
	for _, refresh := range refreshes {
		key := [2]string{refresh.Map, refresh.Spawn}
		if !keys.Valid(refresh.Map, 64) || !keys.Valid(refresh.Spawn, 64) || seen[key] ||
			mode != "" && refresh.Map != mode || refresh.DefeatedAt.IsZero() ||
			!occurredAt.IsZero() && !occurredAt.Equal(refresh.DefeatedAt) ||
			!refresh.ReadyAt.After(refresh.DefeatedAt) ||
			refresh.ReadyAt.Sub(refresh.DefeatedAt) > exploration.MaxGuardRefreshSeconds*time.Second {
			return false
		}
		seen[key] = true
	}
	return true
}

func writeGuardRefreshes(ctx context.Context, tx *sql.Tx, world string, refreshes []guardRefresh) error {
	for _, refresh := range refreshes {
		if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_guard_refreshes AS spawn
			(world_id,map_key,spawn_key,defeated_at,ready_at) VALUES ($1,$2,$3,$4,$5)
			ON CONFLICT (world_id,map_key,spawn_key) DO UPDATE SET defeated_at=EXCLUDED.defeated_at,ready_at=EXCLUDED.ready_at
			WHERE spawn.defeated_at < EXCLUDED.defeated_at`,
			world, refresh.Map, refresh.Spawn, refresh.DefeatedAt, refresh.ReadyAt); err != nil {
			return err
		}
	}
	return nil
}

// LoadGuardCooldowns runs at fresh room publication, after the retired result
// barrier. The next instance records the remaining ticks as a replay input.
func LoadGuardCooldowns(ctx context.Context, tx *sql.Tx, world string, layout *exploration.Layout, rate uint32) ([]byte, error) {
	rows, err := tx.QueryContext(ctx, `SELECT spawn_key,
		ceil(EXTRACT(EPOCH FROM (ready_at-statement_timestamp()))*$3::integer)::bigint
		FROM exploration_guard_refreshes WHERE world_id=$1 AND map_key=$2 AND ready_at>statement_timestamp()
		ORDER BY spawn_key`, world, layout.Key, rate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ordinals := make(map[string]uint32, len(layout.GuardSpawnKeys))
	for i, key := range layout.GuardSpawnKeys {
		ordinals[key] = uint32(i + 1)
	}
	for _, encounter := range layout.CriticalEncounters {
		delete(ordinals, layout.GuardSpawnKeys[encounter.Guard-1])
	}
	var cooldowns []exploration.GuardCooldown
	for rows.Next() {
		var key string
		var ticks int64
		if err := rows.Scan(&key, &ticks); err != nil {
			return nil, err
		}
		if ordinal := ordinals[key]; ordinal != 0 && ticks > 0 {
			cooldowns = append(cooldowns, exploration.GuardCooldown{
				Spawn: ordinal, Ticks: uint32(min(ticks, int64(exploration.MaxGuardRefreshSeconds*rate)))})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return exploration.EncodeGuardCooldowns(cooldowns), nil
}
