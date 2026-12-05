package exploration

import (
	"context"
	"database/sql"
)

func LoadGuardActivationsTx(ctx context.Context, tx *sql.Tx, world string, layout *Layout) ([]GuardCooldown, error) {
	var keys, chests, mechanisms []string
	var delays []int32
	ordinals := make(map[string]uint32)
	for ordinal := 1; ordinal <= layout.DungeonGuardCount(); ordinal++ {
		key := layout.GuardSpawnKey(uint32(ordinal))
		rule := layout.GuardSpawns[key]
		if !rule.NeedsActivation() {
			continue
		}
		keys, chests, mechanisms = append(keys, key), append(chests, rule.RequiresChest), append(mechanisms, rule.RequiresMechanism)
		delays = append(delays, int32(rule.InitialDelaySeconds))
		ordinals[key] = uint32(ordinal)
	}
	if len(keys) == 0 {
		return nil, nil
	}
	// The chest and mechanism contracts are irreversible. The recorded
	// transition starts the delay even if the room stops before seeing it.
	if _, err := tx.ExecContext(ctx, `INSERT INTO exploration_guard_activations(world_id,map_key,spawn_key,ready_at)
		SELECT w.id,$2,rule.spawn,
			COALESCE(GREATEST(chest.claimed_at, used.activated_at),
				statement_timestamp())+make_interval(secs => rule.delay)
		FROM world_states w CROSS JOIN unnest($3::varchar[],$4::varchar[],$5::varchar[],$6::integer[]) rule(spawn,chest,mechanism,delay)
		LEFT JOIN exploration_guard_activations prior ON prior.world_id=w.id AND prior.map_key=$2 AND prior.spawn_key=rule.spawn
		LEFT JOIN expedition_object_states used ON used.world_id=w.id AND used.map_key=$2 AND used.object_key=rule.mechanism
		LEFT JOIN LATERAL (SELECT min(c.claimed_at) claimed_at FROM exploration_collection_receipts c
			WHERE c.world_id=w.id AND c.map_key=$2 AND c.node_key=rule.chest AND c.generation=1) chest ON rule.chest<>''
		WHERE w.id=$1 AND prior.spawn_key IS NULL AND (rule.chest='' OR chest.claimed_at IS NOT NULL)
			AND (rule.mechanism='' OR used.object_key IS NOT NULL)
		ON CONFLICT DO NOTHING`, world, layout.Key, keys, chests, mechanisms, delays); err != nil {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT spawn_key,
		GREATEST(0,ceil(EXTRACT(EPOCH FROM (ready_at-statement_timestamp()))*1000))::bigint
		FROM exploration_guard_activations WHERE world_id=$1 AND map_key=$2 AND spawn_key=ANY($3::varchar[]) ORDER BY spawn_key`,
		world, layout.Key, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var activations []GuardCooldown
	for rows.Next() {
		var key string
		var remaining int64
		if err := rows.Scan(&key, &remaining); err != nil {
			return nil, err
		}
		delay := uint32(min(remaining, int64(layout.GuardSpawns[key].InitialDelaySeconds)*1_000))
		activations = append(activations, GuardCooldown{Spawn: ordinals[key], Activation: &delay})
	}
	return activations, rows.Err()
}
