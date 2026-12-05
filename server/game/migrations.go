package game

import (
	"context"
	"database/sql"
	"embed"
	"fmt"
	"io/fs"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
)

//go:embed migrations/*.sql
var migrations embed.FS

type SchemaStore interface {
	GameplayPersistence
	ApplyMigrations(context.Context, fs.FS, string) error
}

// InstallSchemaTx adds the current game v1 tables after the platform tables.
func InstallSchemaTx(ctx context.Context, tx *sql.Tx) error {
	ddl, err := migrations.ReadFile("migrations/00001_initial.sql")
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, string(ddl)); err != nil {
		return err
	}
	return schema.RecordV1Tx(ctx, tx, "game_schema_version")
}

// Migrate installs the game-owned tables after the platform schema.
func Migrate(ctx context.Context, store SchemaStore) error {
	files, err := fs.Sub(migrations, "migrations")
	if err != nil {
		return err
	}
	if err := store.ApplyMigrations(ctx, files, "game_schema_version"); err != nil {
		return fmt.Errorf("apply game schema: %w", err)
	}
	return CheckSchema(ctx, store)
}

// CheckSchema can run under a read-only provisioning policy at startup.
func CheckSchema(ctx context.Context, store GameplayPersistence) error {
	var version sql.NullInt64
	if err := store.DB().QueryRowContext(ctx, "SELECT MAX(version_id) FROM game_schema_version WHERE is_applied = TRUE").Scan(&version); err != nil {
		return fmt.Errorf("check installed game schema: %w", err)
	}
	if !version.Valid || version.Int64 != 1 {
		return fmt.Errorf("game schema version %v, expected 1", version)
	}
	for _, table := range []struct{ name, columns string }{
		{"player_main_worlds", "world_id"},
		{"player_home_worlds", "world_id"},
		{"player_world_safe_points", "world_id, account_id, map_key, x, y, z"},
		{"player_saves", "account_id, protagonist_id, world_id, world_level, world_level_revision, unlocked_world_level, player_experience, overflow_experience, world_change_after, resume_character_id, resume_map_key, resume_home_world_id, away, quest_revision, quest_landing, visit_origin, home_landing, dungeon_room"},
		{"player_level_milestones", "account_id, level, reached_at"},
		{"player_world_visit_moves", "account_id, id, session_id, character_id, source, target_world, target_room, redirected_from, target, own_return, released, arrived, grant_data, next_attempt, expires_at"},
		{"player_profiles", "account_id, avatar, background, frame, title, signature, birth_month, birth_day"},
		{"player_profile_unlocks", "account_id, kind, item_key"},
		{"player_showcase", "account_id, slot, character_id"},
		{"player_profile_renames", "account_id, request_id, requested_name, requested_revision, result_revision"},
		{"player_stamina", "account_id, balance, progress, settled_at"},
		{"player_stamina_restorations", "account_id, request_id, item_key, response"},
		{"player_formations", "id, account_id, name, first_character_id, second_character_id, third_character_id, active"},
		{"player_character_vitals", "character_id, health"},
		{"player_character_buffs", "layer, character_id, buff_key, expires_at, rule"},
		{"player_food_actions", "account_id, request_id, item_key, character_id, response"},
		{"player_character_affinity", "character_id, experience"},
		{"player_affinity_grants", "character_id, source"},
		{"player_formation_room_projections", "room_id, account_id, revision, signal, payload, applied_host, updated_at, retry_after"},
		{"player_affinity_device_use", "account_id, world_id, map_key, device_key, next_at"},
		{"dungeon_completions", "room_id, room_epoch, mode_key, clear_tick, cleared_at, claim_until, reward_policy, delivery_digest"},
		{"dungeon_returns", "source_room, account_id, character_id, session_id, world_id, world_mode, world_owner, landing, target_room, next_attempt, completed_at, created_at"},
		{"dungeon_entry_worlds", "activity_room, character_id, account_id, session_id, source, created_at"},
		{"dungeon_reward_claims", "room_id, character_id, claimed_at, delivery"},
		{"dungeon_reward_usage", "account_id, activity_key, period, claims"},
		{"dungeon_unlocks", "account_id, activity_key, unlocked_at"},
		{"dungeon_parties", "id, owner_id, request_key, requested_members, world_id, source_room, source_map, source_epoch, activity_key, entrance_key, invite_until, ready_until, check_after, started, activity_room, ended_at"},
		{"dungeon_entry_reservations", "account_id, room_id, token, expires_at"},
		{"dungeon_party_members", "party_id, account_id, accepted_at, character_id, ready_formation, return_landing"},
		{"player_revival_visits", "world_id, account_id, map_key, point_key, visited_at"},
		{"player_revival_passages", "request_key, account_id, character_id, session_id, host_id, source_room, target_room, destination, grant_data, expires_at"},
		{"player_quests", "account_id, quest_key, attempt, step_key, world_id, retry_room_id, entered, entry_authorized, completed, playing, objective_count, reward_receipt, step_since, origin"},
		{"player_quest_participation", "attempt, world_id, started_at, ended_at"},
		{"player_quest_room_projections", "room_id, account_id, generation, activity, retire, applied_host, updated_at, retry_after"},
		{"player_main_quest_runs", "account_id, quest_key, world_id, started_at, ended_at"},
		{"player_quest_defeats", "account_id, quest_key, step_key, event_key"},
		{"player_quest_item_deliveries", "account_id, quest_key, step_key, item_key"},
		{"player_objective_progress", "account_id, objective_key, progress, completed_at, claim_receipt"},
		{"player_stat_counts", "account_id, event_kind, map_key, source_key, total"},
		{"player_stat_events", "account_id, event_kind, event_digest"},
		{"character_growth_actions", "account_id, request_id, request_data, response_data"},
		{"exploration_drops", "id, room_id, map_key, world_id, character_id, position_x, position_y, position_z, space_id, item_key, quantity, expires_at, claimed_at, level_after, experience_after, defeat_epoch, defeat_tick, guard_actor"},
		{"world_boss_rewards", "id, world_id, map_key, room_id, room_epoch, x, y, z, space_id, expires_at, reward"},
		{"world_boss_reward_claims", "reward_id, account_id, claimed_at, delivery"},
		{"exploration_collection_receipts", "world_id, map_key, character_id, node_key, generation, id, item_key, quantity, level_after, experience_after, claimed_at, available_at, delivery"},
		{"exploration_collection_states", "world_id, map_key, node_key, generation, available_at"},
		{"exploration_guard_refreshes", "world_id, map_key, spawn_key, defeated_at, ready_at, boss_reward_id, boss_defeat_room, boss_defeat_tick, boss_ordinal"},
		{"exploration_guard_activations", "world_id, map_key, spawn_key, ready_at"},
		{"exploration_encounter_completions", "world_id, map_key, encounter_key, source_room_id, source_epoch, source_tick, completed_at"},
		{"exploration_encounter_awards", "id, world_id, map_key, encounter_key, character_id, delivery"},
		{"exploration_encounter_declines", "world_id, source_room_id, source_epoch, source_tick, guard_actor"},
		{"farm_actions", "id, world_id, character_id, request_id, operation, plot, revision"},
		{"expedition_object_states", "world_id, map_key, object_key, revision, activated_at, active"},
		{"expedition_object_actions", "id, world_id, character_id, request_id, map_key, object_key, revision, activated_at, active"},
		{"home_furniture", "world_id, map_key, id, item_key, x, z, heading, visit_handle"},
		{"home_furniture_actions", "id, world_id, map_key, character_id, request_id, operation, request_data, item_key, furniture_id, x, z, heading"},
	} {
		rows, err := store.DB().QueryContext(ctx, "SELECT "+table.columns+" FROM "+table.name+" LIMIT 0")
		if err != nil {
			return fmt.Errorf("check %s schema: %w", table.name, err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	return nil
}
