package game

import (
	"context"
	"database/sql"
	"log/slog"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func loadGuardActivations(ctx context.Context, tx *sql.Tx, world string, layout *exploration.Layout) ([]exploration.GuardCooldown, error) {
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
			COALESCE(GREATEST(chest.claimed_at, CASE WHEN rule.mechanism<>'' THEN COALESCE(used.activated_at,w.updated_at) END),
				statement_timestamp())+make_interval(secs => rule.delay)
		FROM world_states w CROSS JOIN unnest($3::varchar[],$4::varchar[],$5::varchar[],$6::integer[]) rule(spawn,chest,mechanism,delay)
		LEFT JOIN exploration_guard_activations prior ON prior.world_id=w.id AND prior.map_key=$2 AND prior.spawn_key=rule.spawn
		LEFT JOIN expedition_object_actions used ON used.world_id=w.id AND used.map_key=$2 AND used.object_key=rule.mechanism
		LEFT JOIN LATERAL (SELECT min(c.claimed_at) claimed_at FROM exploration_collection_receipts c
			WHERE c.world_id=w.id AND c.map_key=$2 AND c.node_key=rule.chest AND c.generation=1) chest ON rule.chest<>''
		WHERE w.id=$1 AND prior.spawn_key IS NULL AND (rule.chest='' OR chest.claimed_at IS NOT NULL)
			AND (rule.mechanism='' OR w.state_data->'objects'->$2::text ? rule.mechanism)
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
	var activations []exploration.GuardCooldown
	for rows.Next() {
		var key string
		var remaining int64
		if err := rows.Scan(&key, &remaining); err != nil {
			return nil, err
		}
		delay := uint32(min(remaining, int64(layout.GuardSpawns[key].InitialDelaySeconds)*1_000))
		activations = append(activations, exploration.GuardCooldown{Spawn: ordinals[key], Activation: &delay})
	}
	return activations, rows.Err()
}

func (s *Service) projectGuardActivations(ctx context.Context, rooms []directory.RoomView, projected map[string]map[uint32]bool,
	logger *slog.Logger) map[string]map[uint32]bool {
	retained := make(map[string]map[uint32]bool)
	for _, room := range rooms {
		layout := s.layouts[room.Mode]
		if !room.Personal || room.WorldID == "" || layout == nil || !layout.HasGuardActivations() {
			continue
		}
		sent := projected[room.ID]
		if sent == nil {
			sent = make(map[uint32]bool)
		}
		retained[room.ID] = sent
		pending := 0
		for _, rule := range layout.GuardSpawns {
			if rule.NeedsActivation() {
				pending++
			}
		}
		if len(sent) == pending {
			continue
		}
		activations, err := postgres.InTx(ctx, s.Store.DB(), func(tx *sql.Tx) ([]exploration.GuardCooldown, error) {
			return loadGuardActivations(ctx, tx, room.WorldID, layout)
		})
		if err != nil {
			if ctx.Err() == nil {
				logger.Warn("Guard activation projection delayed", "room", room.ID, "error", err)
			}
			continue
		}
		for _, gate := range activations {
			if sent[gate.Spawn] {
				continue
			}
			if _, err := s.SignalRoom(ctx, room.ID, exploration.GuardSpawnActivationSignal, gate.EncodeActivation()); err == nil {
				sent[gate.Spawn] = true
			}
		}
	}
	return retained
}
