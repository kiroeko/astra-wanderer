package backend

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io/fs"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/pressly/goose/v3"
)

const schemaVersion int64 = schema.Version

// InstallSchemaTx installs the full platform v1 schema on an empty database.
func InstallSchemaTx(ctx context.Context, tx *sql.Tx) error {
	if err := schema.InstallTx(ctx, tx, platformComponents()...); err != nil {
		return err
	}
	return schema.RecordV1Tx(ctx, tx, "goose_db_version")
}

func (s *Store) Migrate(ctx context.Context) error {
	initial := goose.NewGoMigration(schemaVersion, &goose.GoFunc{RunTx: func(ctx context.Context, tx *sql.Tx) error {
		return schema.InstallTx(ctx, tx, platformComponents()...)
	}}, nil)
	provider, err := goose.NewProvider(goose.DialectPostgres, s.db, nil,
		goose.WithGoMigrations(initial), goose.WithSessionLocker(schemaLocker{}))
	if err != nil {
		return err
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("apply platform schema: %w", err)
	}
	return s.CheckSchema(ctx)
}

// ApplyMigrations installs one component's PostgreSQL migrations. Both
// components use one advisory lock on the session that executes their DDL.
func (s *Store) ApplyMigrations(ctx context.Context, files fs.FS, versionTable string) error {
	provider, err := goose.NewProvider(goose.DialectPostgres, s.db, files,
		goose.WithTableName(versionTable), goose.WithSessionLocker(schemaLocker{}))
	if err != nil {
		return err
	}
	_, err = provider.Up(ctx)
	return err
}

// CheckSchema is read-only so the running game can use a PostgreSQL role with no
// DDL permissions after the database has been initialized.
func (s *Store) CheckSchema(ctx context.Context) error {
	var applied sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT MAX(version_id) FROM goose_db_version WHERE is_applied = TRUE`).Scan(&applied)
	if err != nil {
		return fmt.Errorf("check installed platform schema: %w", err)
	}
	if !applied.Valid || applied.Int64 != schemaVersion {
		return fmt.Errorf("database schema is %d, server requires %d", applied.Int64, schemaVersion)
	}
	if err := schema.CheckSelection(ctx, s.db, platformComponents()...); err != nil {
		return fmt.Errorf("check platform components: %w", err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = current_schema()
		AND table_name IN ('storage_index_scopes', 'storage_index_definitions', 'storage_index_values')`).Scan(&count); err != nil {
		return err
	}
	if count != 3 {
		return errors.New("database is missing required storage index tables")
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND ((table_name = 'storage_objects' AND column_name IN ('read_access', 'server_write_only'))
		OR (table_name = 'storage_index_definitions' AND column_name = 'object_filter')
		OR (table_name = 'storage_index_values' AND column_name = 'number_value' AND data_type = 'numeric'))`).Scan(&count); err != nil {
		return err
	}
	if count != 4 {
		return errors.New("database is missing current storage object policy or index columns")
	}
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.columns WHERE table_schema = current_schema()
		AND ((table_name = 'hosted_rooms' AND column_name = 'create_request')
		OR (table_name = 'room_join_claims' AND column_name IN ('filter_key', 'token', 'expires_at'))
		OR (table_name = 'notifications' AND column_name = 'deleted_at')
		OR (table_name = 'chat_messages' AND column_name IN ('edited_body', 'edited_at')))`).Scan(&count); err != nil {
		return err
	}
	if count != 7 {
		return errors.New("database is missing current room listing, chat, or notification columns")
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.count_win, o.tournament_id, o.attempt_count, o.attempted_at, o.failure_code, o.blocked_at,
		r.digest, r.committed_at, p.character_id
		FROM reward_outbox o LEFT JOIN room_reward_results r ON o.result_id = r.id
		LEFT JOIN room_reward_receipts p ON p.result_id = r.id LIMIT 0`)
	if err != nil {
		return fmt.Errorf("check room reward schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	retirements, err := s.db.QueryContext(ctx, `SELECT r.room_id, r.world_id, r.mode_key, r.host_id, r.holder_incarnation,
		r.room_epoch, r.through_tick, r.pending_ordered_ticks, r.retry_until, r.abandoned_ordered_ticks, r.abandoned_at,
		o.tick, o.world_id FROM room_result_retirements r
		LEFT JOIN room_ordered_result_receipts o ON o.room_id = r.room_id AND o.holder_incarnation = r.holder_incarnation LIMIT 0`)
	if err != nil {
		return fmt.Errorf("check room result retirement schema: %w", err)
	}
	if err := retirements.Close(); err != nil {
		return err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT request_key, payload_hash, response_data FROM multi_update_receipts LIMIT 0`)
	if err != nil {
		return fmt.Errorf("check multi update receipt schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	rows, err = s.db.QueryContext(ctx, `SELECT account_id, author_id, request_id, body, deleted_at FROM account_notes LIMIT 0`)
	if err != nil {
		return fmt.Errorf("check account note schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	checks := []struct{ name, query string }{
		{"business notification receipts", `SELECT source, request_key, payload_hash FROM business_notification_batches LIMIT 0`},
		{"realtime disconnect commands", `SELECT host_id, incarnation, session_id, reason, targets, expires_at FROM realtime_disconnect_commands LIMIT 0`},
		{"online notification delivery", `SELECT s.account_id, s.session_id, s.access_hash, s.expires_at,
			d.messages, d.created_at, d.expires_at FROM online_notification_subscriptions s
			LEFT JOIN online_notification_deliveries d ON d.subscription_id = s.id LIMIT 0`},
		{"announcements", `SELECT id, created_by, request_key, audience, account_id, title, body,
			delivered, created_at, cursor_at, cursor_id, completed_at FROM announcements LIMIT 0`},
		{"host placement", `SELECT role, placement_paused, region, mode_keys, mode_fingerprints, max_rooms, max_connections,
			connections, cpu_percent, memory_percent, load_high FROM room_hosts LIMIT 0`},
		{"mode admission", `SELECT mode_key, paused, changed_at FROM mode_admission LIMIT 0`},
		{"durable room passages", `SELECT source_epoch, source_actor, target_epoch, host_incarnation, access_generation,
			reservation_expires, retained_until, committed_at FROM room_passages LIMIT 0`},
		{"personal worlds", `SELECT w.personal, w.visits_open, w.visit_policy, w.visits_suspended, v.can_edit, g.requested_at, g.approved_until,
			m.room_id, m.previous_room_id, m.session_id, m.token, m.visit_approved_until, m.direct_visit, m.temporary_visit,
			m.host_incarnation, m.recover_until, m.ended_by_owner_offline, p.mode_key, p.x, p.z
			FROM world_states w LEFT JOIN personal_world_visitors v ON v.world_id = w.id
			LEFT JOIN personal_world_visit_requests g ON g.world_id = w.id
			LEFT JOIN personal_world_memberships m ON m.world_id = w.id LEFT JOIN personal_world_positions p ON p.world_id = w.id LIMIT 0`},
		{"personal world map access", `SELECT p.map_key, p.visit_policy, e.account_id, g.map_key, m.visit_map, m.visit_handle
			FROM personal_world_map_visits p CROSS JOIN personal_world_map_editors e
			CROSS JOIN personal_world_visit_requests g CROSS JOIN authorized_personal_world_memberships m LIMIT 0`},
		{"room directory labels and name", `SELECT labels, room_name FROM hosted_rooms LIMIT 0`},
		{"room authority checkpoints", `SELECT r.checkpoint_enabled, r.checkpoint_min_tick, r.match_room, r.recovery_ready, r.recovery_claim, r.recovery_claim_until, s.takeover_resume_hash, s.access_generation,
			s.access_session_id, cp.holder_incarnation, cp.mode_fingerprint, cp.room_epoch, cp.tick, cp.world_revision, cp.principals, cp.digest, cp.checkpoint, cp.recover_until FROM hosted_rooms r
			LEFT JOIN hosted_seats s ON s.room_id = r.id LEFT JOIN hosted_room_checkpoints cp ON cp.room_id = r.id LIMIT 0`},
		{"analytics", `SELECT e.sequence, e.event_key, e.mode_key, e.room_id, e.account_id, e.properties, e.source, e.recorded_at, e.occurred_at
			FROM analytics_events e JOIN analytics_event_kinds k ON k.kind = e.server_kind LIMIT 0`},
		{"room directory publication", `SELECT room_id FROM room_listings LIMIT 0`},
		{"system storage ownership", `SELECT account_owner_id, read_access, server_write_only FROM storage_objects LIMIT 0`},
		{"operator storage receipts", `SELECT actor_id, request_key, payload_hash, result_revision FROM operator_storage_receipts LIMIT 0`},
		{"operator collection grants", `SELECT actor_id, collection_key FROM operator_storage_collection_grants LIMIT 0`},
		{"operator MFA", `SELECT a.operator_mfa_required, f.seed, f.enabled, f.last_counter, f.failed_attempts, f.attempt_until,
			f.challenge_hash, f.credential_hash, f.challenge_expires, c.code_hash FROM accounts a
			LEFT JOIN operator_factors f ON f.account_id = a.id LEFT JOIN operator_recovery_codes c ON c.account_id = f.account_id LIMIT 0`},
		{"operator password policy", `SELECT a.operator_password_failures, a.operator_password_window, a.operator_password_lock,
			r.token_hash, r.expires_at FROM accounts a LEFT JOIN operator_password_resets r ON r.account_id = a.id LIMIT 0`},
		{"operator ACL", `SELECT a.operator_acl_key, t.template_key, t.name, t.description, t.permissions, t.revision FROM accounts a
			LEFT JOIN operator_acl_templates t ON t.template_key = a.operator_acl_key LIMIT 0`},
		{"account login identities", `SELECT email, username, guest, guest_key_hash, deletion_requested_at, room_access_generation FROM accounts LIMIT 0`},
		{"platform identities", `SELECT provider_key, external_id, account_id, revision FROM platform_identities LIMIT 0`},
		{"room access changes", `SELECT c.revision, s.room_access_revoked, s.replaced_by, s.takeover_resume_hash
			FROM room_access_changes c CROSS JOIN auth_sessions s LIMIT 0`},
		{"account profile revision", `SELECT profile_revision FROM accounts LIMIT 0`},
		{"account save slots", `SELECT owner_id, slot, revision, updated_at, value_data FROM account_save_slots LIMIT 0`},
		{"wallet balances", `SELECT character_id, currency_key, balance FROM wallets LIMIT 0`},
		{"wallet ledger", `SELECT l.wallet_delta_count, d.currency_key, d.delta FROM asset_ledger l
			LEFT JOIN asset_ledger_wallet_deltas d ON d.ledger_id = l.id LIMIT 0`},
		{"asset ledger annotations", `SELECT ledger_id, author_kind, author_key, request_key, metadata, reason, created_at
			FROM asset_ledger_annotations LIMIT 0`},
		{"wallet grants", `SELECT currency_deltas,by_mail,delivery FROM operator_grants LIMIT 0`},
		{"shared inventory and mail", `SELECT b.account_id,b.character_id,s.limits,s.items,e.id,e.category,e.level,
			m.source,m.created_at,m.expires_at,l.asset_key,l.quantity,d.request_data,d.result,stock.category
			FROM asset_backpacks b CROSS JOIN asset_inventory_settings s CROSS JOIN asset_equipment e
			CROSS JOIN asset_mail m CROSS JOIN asset_mail_lines l CROSS JOIN asset_deliveries d CROSS JOIN item_stacks stock LIMIT 0`},
		{"platform purchase receipts", `SELECT provider_key, order_id, account_id, character_id, product_key,
			gold, item_key, quantity, amount, currency, external_owner_hash, recorded_at FROM platform_purchases LIMIT 0`},
		{"platform purchase reversals", `SELECT provider_key, order_id, kind, status, confirmed_at, recovered_at
			FROM platform_purchase_reversals LIMIT 0`},
		{"provider subscriptions", `SELECT provider_key, subscription_id, account_id, product_key, external_owner_hash, currency, amount,
			entitlement, period_unit, period_count, billing_status, billing_updated_at, agreement_check_due_at, updated_at, created_at
			FROM platform_subscriptions LIMIT 0`},
		{"provider subscription payments", `SELECT provider_key, transaction_id, subscription_id, state, period_start, period_end,
			updated_at FROM platform_subscription_payments LIMIT 0`},
		{"unfulfilled platform purchase reversals", `SELECT provider_key, order_id, kind, evidence_hash, confirmed_at
			FROM platform_unfulfilled_reversals LIMIT 0`},
		{"platform settlement reports", `SELECT s.cursor_at, s.claim, s.lease_until, s.next_poll_at, s.last_checked_at,
			s.last_success_at, s.last_error, e.transaction_id, e.source_status, e.source_at, e.evidence_hash, e.evidence, e.outcome,
			e.state, e.was_issue, e.attempts, e.retry_at FROM platform_report_sources s
			LEFT JOIN platform_report_entries e ON e.provider_key=s.provider_key LIMIT 0`},
		{"platform merchant scope", `SELECT provider_key, commerce_scope FROM platform_commerce_scopes LIMIT 0`},
		{"platform refund requests", `SELECT provider_key, order_id, status, requested_at, updated_at, next_attempt_at,
			attempt_count, submitted_at, lease_key, lease_until FROM platform_refund_requests LIMIT 0`},
		{"account deletions", `SELECT account_id, request_hash, operator_receipt, requested_at, purge_after, cancel_until,
			retry_at, completed_at, cancelled_at FROM account_deletions LIMIT 0`},
		{"account email verification", `SELECT account_id, email, token_hash, created_at, expires_at, verified_at
			FROM account_email_verifications LIMIT 0`},
		{"chat channel presence", `SELECT channel_scope, channel_key, session_id, presence_id, owner_id, access_hash,
			binding, character_id, hidden, delivery, expires_at FROM chat_channel_presence LIMIT 0`},
		{"chat live payloads", `SELECT scope, channel_key, sequence, sender_id, payload, recipients, expires_at FROM chat_live_deliveries LIMIT 0`},
		{"temporary chat receipts", `SELECT sender_id, request_key, payload_hash, sequence, created_at FROM chat_temporary_receipts LIMIT 0`},
		{"realtime streams", `SELECT s.kind, s.stream_key, s.expires_at, s.reliable_sequence, s.latest_sequence,
			s.publish_second, s.published_in_second, a.account_id, p.session_id, p.presence_id, p.connection_id, p.status,
			p.hidden, p.access_hash, p.joined_sequence, p.expires_at, m.reliable, m.sequence, m.kind, m.is_binary,
			m.recipients, m.payload, m.expires_at FROM realtime_streams s LEFT JOIN realtime_stream_accounts a ON a.stream_id = s.id
			LEFT JOIN realtime_stream_members p ON p.stream_id = s.id LEFT JOIN realtime_stream_messages m ON m.stream_id = s.id LIMIT 0`},
		{"operator invitations", `SELECT username, email, id, inviter_id, display_name, role, template_key, template_revision, mfa_required,
			token_hash, expires_at FROM operator_invitations LIMIT 0`},
		{"scoreboards", `SELECT b.id, b.board_key, b.name, b.sort_order, b.score_rule, b.created_at, b.reset_seconds,
			b.reset_offset_seconds, b.reset_cron, b.max_submissions, e.participant_id, e.score, e.secondary_score, e.window_id, e.submissions, e.active, e.revision,
			e.historical_score, e.historical_secondary_score, e.historical_hidden, e.historical_revision,
			e.published_score, e.published_secondary_score, e.published_active,
			r.request_key, r.participant_id, r.payload_hash, r.response_data, p.name FROM scoreboards b LEFT JOIN scoreboard_entries e ON e.board_id = b.id
			LEFT JOIN scoreboard_participant_names p ON p.id = e.participant_id
			LEFT JOIN scoreboard_requests r ON r.board_id = b.id LIMIT 0`},
		{"scoreboard reset listeners", `SELECT board_id, listener_key, next_window_id, next_at FROM scoreboard_reset_listeners LIMIT 0`},
		{"operator change receipts", `SELECT actor_id, request_key, payload_hash, response_data FROM operator_mutation_receipts LIMIT 0`},
		{"room control operations", `SELECT operation_id, actor_id, request_key, room_id, control_kind, authority, revision, payload_hash, payload, previous_policy, applied_room, cancelled FROM room_control_operations LIMIT 0`},
		{"operator chat removal receipts", `SELECT actor_id, request_key, payload_hash, removed, more FROM operator_chat_removal_receipts LIMIT 0`},
		{"guild directory", `SELECT description, language, avatar_url, metadata, max_members, revision, created_at FROM guilds LIMIT 0`},
		{"guild applications", `SELECT guild_id, account_id, state, created_at, decided_at FROM guild_applications LIMIT 0`},
		{"guild bans", `SELECT guild_id, account_id, banned_by, issuer_kind, banned_at, expires_at FROM guild_bans LIMIT 0`},
		{"social relationships", `SELECT f.created_at, f.first_metadata, f.second_metadata, b.created_at
			FROM friendships f CROSS JOIN account_blocks b LIMIT 0`},
		{"game config contracts", `SELECT config_key, definition_hash, schema_data, default_data FROM config_contracts LIMIT 0`},
		{"game config releases", `SELECT is_reset, notice_pending, segment_id FROM config_releases LIMIT 0`},
		{"account segments", `SELECT id, description, rule_hash FROM account_segments LIMIT 0`},
		{"match confirmation", `SELECT t.confirm_until, m.confirmed_at, m.confirmed_admission FROM match_tickets t
			LEFT JOIN match_ticket_members m ON m.ticket_id = t.id LIMIT 0`},
		{"match queue positions", `SELECT mode_key, next_created_at, next_ticket_id FROM match_queue_positions LIMIT 0`},
		{"tournament lifecycle", `SELECT t.open_event_queued, t.canceled_at, t.settlement_retry_at, t.payout_completed_at, l.listener_key, l.registered_at,
			d.tournament_id, d.listener_key, d.phase, d.next_at, d.completed_at FROM tournaments t
			LEFT JOIN tournament_lifecycle_deliveries d ON d.tournament_id = t.id
			LEFT JOIN tournament_lifecycle_listeners l ON l.listener_key = d.listener_key LIMIT 0`},
		{"tournament series", `SELECT s.id, s.series_key, s.mode_key, s.name, s.starts_at, s.ends_at, s.duration_seconds,
			s.reset_seconds, s.reset_offset_seconds, s.reset_cron, s.reward_gold, s.reward_item, s.reward_qty, s.next_starts_at, s.last_scan_at,
			s.max_entrants, s.max_attempts, s.scoring, s.sort_order, s.score_rule,
			t.series_id, t.one_off_name, t.max_entrants, t.max_attempts, t.entrant_count, t.scoring, t.sort_order, t.score_rule
			FROM tournament_series s LEFT JOIN tournaments t ON t.series_id = s.id LIMIT 0`},
		{"tournament entries", `SELECT e.attempts_used, e.extra_attempts, e.revision, e.disqualified, e.historical_wins, e.historical_hidden,
			e.historical_revision, e.published_wins, e.published_hidden, e.scoring, e.sort_order,
			e.score, e.secondary_score, e.historical_score, e.historical_secondary_score, e.ranked, e.published_ranked,
			e.rank_primary, e.rank_secondary, e.published_primary, e.published_secondary,
			o.tournament_id, o.character_id, o.request_key, o.payload_hash, o.response_data FROM tournament_entries e
			LEFT JOIN tournament_entry_operations o ON o.tournament_id = e.tournament_id AND o.character_id = e.character_id LIMIT 0`},
		{"party directory", `SELECT p.join_policy, p.listed, p.labels, r.id, r.account_id, r.created_at, r.expires_at
			FROM parties p LEFT JOIN party_join_requests r ON r.party_id = p.id LIMIT 0`},
		{"party live data", `SELECT p.relay_sequence, m.member_instance, d.sequence, d.sender_account_id, d.sender_session_id,
			d.op_code, d.payload, d.created_at FROM parties p LEFT JOIN party_members m ON m.party_id = p.id
			LEFT JOIN party_data_messages d ON d.party_id = p.id LIMIT 0`},
		{"presence subscriptions", `SELECT f.session_id, f.watcher_id, f.target_id, t.status_text, t.updated_at
			FROM presence_follows f LEFT JOIN presence_statuses t ON t.session_id = f.session_id LIMIT 0`},
		{"connected game presence", `SELECT in_game FROM online_game_presence LIMIT 0`},
	}
	var platformTriggers int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_trigger
		WHERE NOT tgisinternal AND tgenabled IN ('O', 'A')
		AND ((tgrelid = 'public.live_topics'::regclass AND tgname = 'astra_live_topic_wake')
		OR (tgname = 'astra_presence_wake' AND tgrelid IN ('public.account_presence'::regclass,
			'public.presence_statuses'::regclass, 'public.presence_follows'::regclass))
		OR (tgrelid = 'public.accounts'::regclass AND tgname = 'astra_account_email_changed')
		OR (tgrelid = 'public.characters'::regclass AND tgname = 'astra_bind_character_to_scoreboards')
		OR (tgrelid = 'public.scoreboard_requests'::regclass AND tgname = 'scoreboard_forget_participant_response'))`).Scan(&platformTriggers); err != nil {
		return fmt.Errorf("check platform schema triggers: %w", err)
	}
	if platformTriggers != 7 {
		return errors.New("database is missing enabled platform triggers")
	}
	for _, check := range checks {
		rows, err := s.db.QueryContext(ctx, check.query)
		if err != nil {
			return fmt.Errorf("check %s schema: %w", check.name, err)
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	var analyticsKinds int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM analytics_event_kinds WHERE kind IN ($1,$2,$3,$4,$5)`,
		roomCreatedAnalytics, roomRemovedAnalytics, seatJoinedAnalytics, seatResumedAnalytics, seatLeftAnalytics).Scan(&analyticsKinds); err != nil {
		return fmt.Errorf("check built-in analytics kinds: %w", err)
	}
	if analyticsKinds != 5 {
		return errors.New("database is missing current room and seat analytics kinds")
	}
	return nil
}

type schemaLocker struct{}

func (schemaLocker) SessionLock(ctx context.Context, conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	probe := time.NewTicker(25 * time.Millisecond)
	defer probe.Stop()
	for {
		var locked bool
		if err := conn.QueryRowContext(ctx, `SELECT pg_try_advisory_lock($1)`, schema.AdvisoryLockKey).Scan(&locked); err != nil {
			// A reply may have been lost after PostgreSQL acquired the lock.
			discardSchemaSession(conn)
			return fmt.Errorf("acquire PostgreSQL schema lock: %w", err)
		}
		if locked {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("another process owns the PostgreSQL schema lock: %w", ctx.Err())
		case <-probe.C:
		}
	}
}

func (schemaLocker) SessionUnlock(ctx context.Context, conn *sql.Conn) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	var released bool
	err := conn.QueryRowContext(ctx, `SELECT pg_advisory_unlock($1)`, schema.AdvisoryLockKey).Scan(&released)
	if err == nil && released {
		return nil
	}
	// Discard the connection so an uncertain lock cannot return to the pool.
	discardSchemaSession(conn)
	return errors.Join(err, errors.New("release PostgreSQL schema lock"))
}

func discardSchemaSession(conn *sql.Conn) {
	_ = conn.Raw(func(any) error { return driver.ErrBadConn })
}
