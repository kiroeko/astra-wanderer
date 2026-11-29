package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"
)

const (
	maxAccountExportBytes = 32 << 20
	maxAccountExportRows  = 100_000
)

// ErrAccountExportTooLarge means the snapshot exceeded its budget. Callers
// must return an error instead of serving a partial archive.
var ErrAccountExportTooLarge = errors.New("account export exceeds its size limit")

func writeAccountExport(w http.ResponseWriter, data AccountExport) error {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="astra-account-v1.json"`)
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(30 * time.Second))
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	// At this point the response may already have started writing.
	_ = encoder.Encode(data)
	return nil
}

type AccountExportProfile struct {
	ID              string     `json:"id"`
	Email           string     `json:"email"`
	Username        string     `json:"username"`
	DisplayName     string     `json:"display_name"`
	Role            Role       `json:"role"`
	Guest           bool       `json:"guest"`
	CreatedAt       time.Time  `json:"created_at"`
	EmailVerifiedAt *time.Time `json:"email_verified_at"`
}

// AccountExport is the portable v1 player-data snapshot. Each collection has
// an explicit SQL projection so storage columns added later stay private.
type AccountExport struct {
	FormatVersion         uint32               `json:"format_version"`
	ExportedAt            time.Time            `json:"exported_at"`
	Account               AccountExportProfile `json:"account"`
	PlatformIdentities    []json.RawMessage    `json:"platform_identities"`
	Characters            []json.RawMessage    `json:"characters"`
	StorageObjects        []json.RawMessage    `json:"storage_objects"`
	SaveSlots             []json.RawMessage    `json:"save_slots"`
	Worlds                []json.RawMessage    `json:"worlds"`
	Wallets               []json.RawMessage    `json:"wallets"`
	Items                 []json.RawMessage    `json:"items"`
	AssetLedger           []json.RawMessage    `json:"asset_ledger"`
	RoomRewards           []json.RawMessage    `json:"room_rewards"`
	PlatformPurchases     []json.RawMessage    `json:"platform_purchases"`
	PlatformSubscriptions []json.RawMessage    `json:"platform_subscriptions"`
	SubscriptionPayments  []json.RawMessage    `json:"platform_subscription_payments"`
	Trades                []json.RawMessage    `json:"trades"`
	LeaderboardScores     []json.RawMessage    `json:"leaderboard_scores"`
	ScoreboardEntries     []json.RawMessage    `json:"scoreboard_entries"`
	TournamentEntries     []json.RawMessage    `json:"tournament_entries"`
	Friends               []json.RawMessage    `json:"friends"`
	FriendRequests        []json.RawMessage    `json:"friend_requests"`
	BlockedAccounts       []json.RawMessage    `json:"blocked_accounts"`
	GuildMemberships      []json.RawMessage    `json:"guild_memberships"`
	GuildInvites          []json.RawMessage    `json:"guild_invites"`
	GuildApplications     []json.RawMessage    `json:"guild_applications"`
	GuildBans             []json.RawMessage    `json:"guild_bans"`
	PartyMemberships      []json.RawMessage    `json:"party_memberships"`
	PartyInvites          []json.RawMessage    `json:"party_invites"`
	PartyJoinRequests     []json.RawMessage    `json:"party_join_requests"`
	PartyData             []json.RawMessage    `json:"party_data"`
	Messages              []json.RawMessage    `json:"messages"`
	Notifications         []json.RawMessage    `json:"notifications"`
	PresenceStatuses      []json.RawMessage    `json:"presence_statuses"`
	PresenceFollows       []json.RawMessage    `json:"presence_follows"`
	GameData              json.RawMessage      `json:"game_data,omitempty"`
}

// AccountExportGameData selects the application's approved owned data from
// the same read-only snapshot as the platform data.
type AccountExportGameData func(context.Context, *sql.Tx, string) (json.RawMessage, error)

// ExportAccount reads the approved fields for one account in a single
// read-only snapshot. The caller authorizes access to the target account.
func (s *Store) ExportAccount(ctx context.Context, accountID string, game AccountExportGameData) (AccountExport, error) {
	return s.exportAccount(ctx, accountID, game, nil)
}

func (s *Store) exportAccount(ctx context.Context, accountID string, game AccountExportGameData,
	guard func(context.Context, *sql.Tx) error) (AccountExport, error) {
	if !ValidKey(accountID, 64) {
		return AccountExport{}, ErrInvalid
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return AccountExport{}, err
	}
	defer tx.Rollback()

	if guard != nil {
		if err := guard(ctx, tx); err != nil {
			return AccountExport{}, err
		}
	}

	export := AccountExport{FormatVersion: 1}
	profile := &export.Account
	err = tx.QueryRowContext(ctx, `SELECT a.id, a.email, a.username, a.display_name, a.role, a.guest, a.created_at,
		v.verified_at, transaction_timestamp()
		FROM accounts a LEFT JOIN account_email_verifications v ON v.account_id = a.id AND v.email = a.email
		WHERE a.id = $1 AND a.deletion_requested_at IS NULL`, accountID).Scan(&profile.ID, &profile.Email, &profile.Username, &profile.DisplayName,
		&profile.Role, &profile.Guest, &profile.CreatedAt, &profile.EmailVerifiedAt, &export.ExportedAt)
	if IsMissing(err) {
		return AccountExport{}, ErrNotFound
	}
	if err != nil {
		return AccountExport{}, err
	}

	budget := accountExportBudget{rows: maxAccountExportRows, bytes: maxAccountExportBytes}
	for _, section := range export.sections() {
		values, err := readAccountExportSection(ctx, tx, accountID, section.query, &budget)
		if err != nil {
			return AccountExport{}, fmt.Errorf("export account %s: %w", section.name, err)
		}
		*section.destination = values
	}
	if game != nil {
		export.GameData, err = game(ctx, tx, accountID)
		if err != nil {
			return AccountExport{}, err
		}
		if len(export.GameData) > budget.bytes {
			return AccountExport{}, ErrAccountExportTooLarge
		}
		if len(export.GameData) != 0 && !json.Valid(export.GameData) {
			return AccountExport{}, errors.New("invalid game data in account export")
		}
	}
	if err := tx.Commit(); err != nil {
		return AccountExport{}, err
	}
	return export, nil
}

type accountExportBudget struct {
	rows, bytes int
}

func readAccountExportSection(ctx context.Context, tx *sql.Tx, accountID, query string, budget *accountExportBudget) ([]json.RawMessage, error) {
	// Request one overflow row to distinguish a full section from a truncated
	// one. SQL withholds bodies beyond the remaining byte budget even if
	// closing the result drains more rows.
	rows, err := tx.QueryContext(ctx, `SELECT
		CASE WHEN sum(octet_length(payload)) OVER (ROWS UNBOUNDED PRECEDING) <= $3 THEN payload END
		FROM (SELECT row_to_json(export_row)::text AS payload FROM (`+query+` LIMIT $2) export_row) encoded`,
		accountID, budget.rows+1, budget.bytes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]json.RawMessage, 0)
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, err
		}
		if payload == nil || len(payload) > budget.bytes || budget.rows == 0 {
			return nil, ErrAccountExportTooLarge
		}
		budget.rows--
		budget.bytes -= len(payload)
		result = append(result, json.RawMessage(payload))
	}
	return result, rows.Err()
}

type accountExportSection struct {
	name        string
	destination *[]json.RawMessage
	query       string
}

func (export *AccountExport) sections() []accountExportSection {
	// Decimal strings retain arbitrary database IDs, counters and revisions
	// when the document is opened by consumers using JavaScript numbers.
	return []accountExportSection{
		{"platform_identities", &export.PlatformIdentities, `SELECT provider_key, external_id FROM platform_identities
			WHERE account_id = $1 ORDER BY provider_key`},
		{"characters", &export.Characters, `SELECT id, name, template_key AS template, save_data AS save,
			save_version::text AS revision, created_at, updated_at FROM characters WHERE account_id = $1 ORDER BY id`},
		{"storage_objects", &export.StorageObjects, `SELECT collection_key AS collection, object_key AS key, format_version,
			revision, value_data AS value, read_access, server_write_only FROM storage_objects
			WHERE owner_id = $1 ORDER BY collection_key, object_key`},
		{"save_slots", &export.SaveSlots, `SELECT slot, value_data AS value FROM account_save_slots
			WHERE owner_id = $1 ORDER BY slot`},
		// A shared world's internal snapshot may contain data about visitors.
		{"worlds", &export.Worlds, `SELECT id, mode_key AS mode, format_version, revision::text AS revision, updated_at
			FROM world_states WHERE owner_id = $1 ORDER BY mode_key, id`},
		{"wallets", &export.Wallets, `SELECT w.character_id, w.currency_key AS currency, w.balance FROM wallets w
			JOIN characters c ON c.id = w.character_id WHERE c.account_id = $1 ORDER BY w.character_id, w.currency_key`},
		{"items", &export.Items, `SELECT i.character_id, i.item_key, i.quantity FROM item_stacks i
			JOIN characters c ON c.id = i.character_id WHERE c.account_id = $1 ORDER BY i.character_id, i.item_key`},
		{"asset_ledger", &export.AssetLedger, `SELECT l.id::text AS id, l.character_id, l.source, l.receipt_id,
			COALESCE((SELECT jsonb_object_agg(d.currency_key, d.delta) FROM asset_ledger_wallet_deltas d
				WHERE d.ledger_id = l.id), '{}'::jsonb) AS currency_deltas,
			l.item_key, l.item_delta, l.created_at FROM asset_ledger l
			JOIN characters c ON c.id = l.character_id WHERE c.account_id = $1 ORDER BY l.id`},
		{"room_rewards", &export.RoomRewards, `SELECT r.result_id, r.character_id, r.gold, r.item_key, r.quantity,
			s.mode_key AS mode, s.committed_at FROM room_reward_receipts r
			JOIN characters c ON c.id = r.character_id JOIN room_reward_results s ON s.id = r.result_id
			WHERE c.account_id = $1 ORDER BY r.result_id, r.character_id`},
		{"platform_purchases", &export.PlatformPurchases, `SELECT p.provider_key, p.order_id, p.character_id, p.product_key,
			p.gold, p.item_key, p.quantity, p.amount::text AS amount, p.currency FROM platform_purchases p
			JOIN characters c ON c.id = p.character_id WHERE p.account_id = $1 AND c.account_id = $1
			ORDER BY p.provider_key, p.order_id`},
		{"platform_subscriptions", &export.PlatformSubscriptions, `SELECT provider_key, subscription_id, product_key, currency,
			amount::text AS amount, entitlement, period_unit, period_count, billing_status, billing_updated_at, created_at, updated_at
			FROM platform_subscriptions WHERE account_id = $1 ORDER BY provider_key, subscription_id`},
		{"platform_subscription_payments", &export.SubscriptionPayments, `SELECT p.provider_key, p.subscription_id, p.transaction_id,
			p.state, p.period_start, p.period_end, p.updated_at FROM platform_subscription_payments p
			JOIN platform_subscriptions s USING (provider_key, subscription_id)
			WHERE s.account_id = $1 ORDER BY p.provider_key, p.subscription_id, p.period_start, p.transaction_id`},
		{"trades", &export.Trades, `SELECT t.id, t.seller_id, t.buyer_id, t.item_key, t.quantity::text AS quantity,
			t.price::text AS price, t.status, t.created_at, t.expires_at FROM trade_offers t JOIN (
				SELECT f.id FROM characters c JOIN trade_offers f ON f.seller_id = c.id WHERE c.account_id = $1
				UNION
				SELECT f.id FROM characters c JOIN trade_offers f ON f.buyer_id = c.id WHERE c.account_id = $1
			) own ON own.id = t.id ORDER BY t.id`},
		{"leaderboard_scores", &export.LeaderboardScores, `SELECT l.mode_key AS mode, l.season_id, l.character_id, l.wins::text AS wins
			FROM leaderboard_scores l JOIN characters c ON c.id = l.character_id WHERE c.account_id = $1
			ORDER BY l.mode_key, l.season_id, l.character_id`},
		{"scoreboard_entries", &export.ScoreboardEntries, `SELECT s.board_key, e.window_id::text AS window_id, e.character_id,
			e.score, e.secondary_score, e.submissions, e.active, e.revision::text AS revision,
			e.historical_score, e.historical_secondary_score, e.historical_hidden, e.historical_revision::text AS historical_revision
			FROM scoreboard_entries e
			JOIN characters c ON c.id = e.character_id JOIN scoreboards s ON s.id = e.board_id
			WHERE c.account_id = $1 ORDER BY s.board_key, e.window_id, e.character_id`},
		{"tournament_entries", &export.TournamentEntries, `SELECT e.tournament_id, e.character_id, e.joined_at,
			e.wins::text AS wins, e.attempts_used::text AS attempts_used, e.extra_attempts,
			e.revision::text AS revision, e.disqualified, e.historical_wins::text AS historical_wins,
			e.historical_hidden, e.historical_revision::text AS historical_revision,
			e.score, e.secondary_score, e.historical_score, e.historical_secondary_score
			FROM tournament_entries e JOIN characters c ON c.id = e.character_id
			WHERE c.account_id = $1 ORDER BY e.tournament_id, e.character_id`},
		{"friends", &export.Friends, `SELECT CASE WHEN first_id = $1 THEN second_id ELSE first_id END AS account_id,
			created_at, CASE WHEN first_id = $1 THEN first_metadata ELSE second_metadata END AS metadata
			FROM friendships WHERE first_id = $1 OR second_id = $1 ORDER BY account_id`},
		{"friend_requests", &export.FriendRequests, `SELECT id, sender_id, target_id, created_at FROM friend_requests
			WHERE sender_id = $1 OR target_id = $1 ORDER BY id`},
		{"blocked_accounts", &export.BlockedAccounts, `SELECT target_id AS account_id, created_at FROM account_blocks
			WHERE blocker_id = $1 ORDER BY target_id`},
		{"guild_memberships", &export.GuildMemberships, `SELECT m.guild_id, g.name, m.member_role, m.joined_at
			FROM guild_members m JOIN guilds g ON g.id = m.guild_id WHERE m.account_id = $1 ORDER BY m.guild_id`},
		{"guild_invites", &export.GuildInvites, `SELECT guild_id, expires_at FROM guild_invites WHERE account_id = $1 ORDER BY guild_id`},
		{"guild_applications", &export.GuildApplications, `SELECT id, guild_id, state, created_at, decided_at FROM guild_applications
			WHERE account_id = $1 ORDER BY id`},
		{"guild_bans", &export.GuildBans, `SELECT guild_id, issuer_kind, banned_at, expires_at FROM guild_bans
			WHERE account_id = $1 ORDER BY guild_id`},
		{"party_memberships", &export.PartyMemberships, `SELECT m.party_id, m.character_id, m.ready, m.joined_at, p.leader_id = $1 AS is_leader
			FROM party_members m JOIN parties p ON p.id = m.party_id WHERE m.account_id = $1 ORDER BY m.party_id`},
		{"party_invites", &export.PartyInvites, `SELECT id, party_id, inviter_id, target_id, expires_at FROM party_invites
			WHERE inviter_id = $1 OR target_id = $1 ORDER BY id`},
		{"party_join_requests", &export.PartyJoinRequests, `SELECT id, party_id, created_at, expires_at FROM party_join_requests
			WHERE account_id = $1 ORDER BY id`},
		{"party_data", &export.PartyData, `SELECT party_id, sequence::text AS sequence, op_code::text AS op_code,
			replace(encode(payload, 'base64'), chr(10), '') AS payload_base64, created_at FROM party_data_messages
			WHERE sender_account_id = $1 ORDER BY party_id, sequence`},
		{"messages", &export.Messages, `SELECT id::text AS id, scope, channel_key AS channel,
			CASE WHEN removed_at IS NULL THEN COALESCE(edited_body, body) END AS body, created_at, edited_at, removed_at
			FROM chat_messages WHERE sender_id = $1 ORDER BY chat_messages.id`},
		{"notifications", &export.Notifications, `SELECT id::text AS id, kind, CASE WHEN deleted_at IS NULL THEN body END AS data,
			read_at, deleted_at, created_at FROM notifications WHERE account_id = $1 ORDER BY notifications.id`},
		{"presence_statuses", &export.PresenceStatuses, `SELECT ps.status_text AS status, ps.updated_at FROM presence_statuses ps
			JOIN account_presence p ON p.session_id = ps.session_id WHERE p.account_id = $1 ORDER BY ps.updated_at, ps.session_id`},
		{"presence_follows", &export.PresenceFollows, `SELECT DISTINCT target_id AS account_id FROM presence_follows
			WHERE watcher_id = $1 ORDER BY account_id`},
	}
}
