package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/services/community/inbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/community/relationships"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	characterstore "github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

// ErrAccountDeletionPending tells the durable worker to retry after room and
// match activity has settled. The account stays inaccessible while it waits.
var ErrAccountDeletionPending = errors.New("account deletion is waiting for active room or match work")

// purgeAccountData runs in the transaction that completes the durable request.
// Authentication and room eviction have already run. Locks below keep writes
// that raced with revocation from recreating data after the purge.
func (s *Store) purgeAccountData(ctx context.Context, tx *sql.Tx, account string, game AccountPurgeGameData) error {
	if err := matchmaking.LockAccountActivityTx(ctx, tx); err != nil {
		return accountMatchActivityError(err)
	}
	// Tournament settlement and reward application lock tournaments before
	// accounts and characters. Take the same ordering for affected rounds.
	if _, err := tx.ExecContext(ctx, `SELECT t.id FROM tournaments t WHERE EXISTS (
		SELECT 1 FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = t.id AND c.account_id = $1
	) OR t.winner_id IN (SELECT id FROM characters WHERE account_id = $1) ORDER BY t.id FOR UPDATE`, account); err != nil {
		return err
	}
	if err := identity.LockAccountPendingDeletionForUpdate(ctx, tx, account); err != nil {
		if IsMissing(err) {
			return ErrNotFound
		}
		return err
	}
	characters, err := characterstore.LockOwnedIDs(ctx, tx, account)
	if err != nil {
		return err
	}
	if err := checkAccountRoomsReleased(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account rooms: %w", err)
	}
	if err := matchmaking.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account matches: %w", accountMatchActivityError(err))
	}
	if err := purgeAccountParty(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account party: %w", err)
	}
	if err := s.Guilds.RetireAccountTx(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account guild: %w", err)
	}
	if err := purgeAccountCommunication(ctx, tx, account, characters); err != nil {
		return fmt.Errorf("purge account communication: %w", err)
	}
	if err := purgeAccountEconomy(ctx, tx, account, characters); err != nil {
		return fmt.Errorf("purge account economy: %w", err)
	}
	if game != nil {
		if err := game(ctx, tx, account); err != nil {
			return fmt.Errorf("purge game account data: %w", err)
		}
	}
	if err := execDeletionQueries(ctx, tx, []string{
		`DELETE FROM account_notes WHERE account_id = $1 OR author_id = $1`,
		`DELETE FROM operator_invitations WHERE inviter_id = $1`,
		`DELETE FROM password_resets WHERE account_id = $1`,
		`DELETE FROM platform_identities WHERE account_id = $1`,
		`DELETE FROM auth_sessions WHERE account_id = $1`,
	}, account); err != nil {
		return err
	}
	if err := worlds.DeleteOwnedTx(ctx, tx, account); err != nil {
		return err
	}
	if err := characterstore.DeleteOwned(ctx, tx, account); err != nil {
		return err
	}
	return execDeletionQueries(ctx, tx, []string{
		`DELETE FROM live_topics WHERE topic IN ('inbox:' || $1, 'party:' || $1, 'match:' || $1)`,
		`DELETE FROM accounts WHERE id = $1`,
	}, account)
}

func execDeletionQueries(ctx context.Context, tx *sql.Tx, queries []string, args ...any) error {
	for _, query := range queries {
		if _, err := tx.ExecContext(ctx, query, args...); err != nil {
			return err
		}
	}
	return nil
}

func accountMatchActivityError(err error) error {
	if errors.Is(err, matchmaking.ErrBusy) {
		return ErrAccountDeletionPending
	}
	return err
}

func checkAccountRoomsReleased(ctx context.Context, tx *sql.Tx, account string) error {
	// Require the room host or the lease sweeper to finish. A committed lease
	// can appear expired while a timely renewal still holds the host row lock.
	var placed bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM hosted_rooms r WHERE `+accountRoomFootprint+`
	)`, account).Scan(&placed); err != nil {
		return err
	}
	if placed {
		return ErrAccountDeletionPending
	}
	return nil
}

func purgeAccountParty(ctx context.Context, tx *sql.Tx, account string) error {
	var party, leader string
	err := tx.QueryRowContext(ctx, `SELECT p.id, p.leader_id FROM parties p
		WHERE p.leader_id = $1 OR EXISTS (SELECT 1 FROM party_members m WHERE m.party_id = p.id AND m.account_id = $1)
		FOR UPDATE`, account).Scan(&party, &leader)
	if err != nil && !IsMissing(err) {
		return err
	}
	if party != "" {
		if _, err := tx.ExecContext(ctx, `DELETE FROM party_members WHERE party_id = $1 AND account_id = $2`, party, account); err != nil {
			return err
		}
		if leader == account {
			var successor string
			err := tx.QueryRowContext(ctx, `SELECT account_id FROM party_members WHERE party_id = $1
				ORDER BY joined_at, account_id LIMIT 1`, party).Scan(&successor)
			if IsMissing(err) {
				_, err = tx.ExecContext(ctx, `DELETE FROM parties WHERE id = $1`, party)
			} else if err == nil {
				_, err = tx.ExecContext(ctx, `UPDATE parties SET leader_id = $2 WHERE id = $1`, party, successor)
			}
			if err != nil {
				return err
			}
		}
		if err := publishPartyChange(ctx, tx, party); err != nil {
			return err
		}
	}
	return execDeletionQueries(ctx, tx, []string{
		`DELETE FROM party_invites WHERE inviter_id = $1 OR target_id = $1`,
		`DELETE FROM party_data_messages WHERE sender_account_id = $1`,
	}, account)
}

func purgeAccountCommunication(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	if err := execDeletionQueries(ctx, tx, []string{
		`WITH removed AS (DELETE FROM chat_messages WHERE sender_id = $1 RETURNING scope, channel_key)
			INSERT INTO live_topics (topic) SELECT DISTINCT 'chat:' || scope || ':' || channel_key FROM removed ORDER BY 1
			ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`,
		`WITH removed AS (DELETE FROM chat_channel_presence WHERE session_id IN (
			SELECT id FROM auth_sessions WHERE account_id = $1) RETURNING channel_scope, channel_key)
			INSERT INTO live_topics (topic) SELECT DISTINCT 'chat-members:' || channel_scope || ':' || channel_key FROM removed ORDER BY 1
			ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`,
		`DELETE FROM account_presence WHERE account_id = $1`,
	}, account); err != nil {
		return err
	}
	if err := relationships.RetireAccountTx(ctx, tx, account); err != nil {
		return err
	}
	if err := announcements.DeleteRecipient(ctx, tx, account); err != nil {
		return err
	}
	return inbox.RetireAccountTx(ctx, tx, account, characters)
}

func purgeAccountEconomy(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	// Keep provider/order purchase receipts and reward result digests. Neither
	// deleting a recipient nor recreating a login can make a payout reusable.
	if err := assets.DeleteBalancesInTx(ctx, tx, characters); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM room_reward_receipts WHERE character_id = ANY($1::varchar[])`, characters); err != nil {
		return err
	}
	if err := assets.DeleteHistoryInTx(ctx, tx, characters); err != nil {
		return err
	}
	if err := execDeletionQueries(ctx, tx, []string{
		`DELETE FROM trade_offers WHERE seller_id = ANY($1::varchar[]) OR buyer_id = ANY($1::varchar[])`,
		`DELETE FROM leaderboard_scores WHERE character_id = ANY($1::varchar[])`,
		`WITH removed AS (DELETE FROM tournament_entries WHERE character_id = ANY($1::varchar[]) RETURNING tournament_id),
			counts AS (SELECT tournament_id, COUNT(*) AS removed_count FROM removed GROUP BY tournament_id)
			UPDATE tournaments t SET entrant_count = entrant_count - counts.removed_count FROM counts WHERE t.id = counts.tournament_id`,
		`UPDATE tournaments SET winner_id = NULL WHERE winner_id = ANY($1::varchar[])`,
	}, characters); err != nil {
		return err
	}
	if err := characterstore.RecordDeletedIDs(ctx, tx, characters); err != nil {
		return err
	}
	if err := scoreboards.ClearCharacterReceiptsTx(ctx, tx, characters); err != nil {
		return err
	}
	return scrubAccountReceipts(ctx, tx, account, characters)
}

func scrubAccountReceipts(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	// A batch can include other players, so keep its digest and filter only
	// the removed player's rows. Preserve request keys to prevent reapplication.
	return execDeletionQueries(ctx, tx, []string{
		`WITH targets AS (
			SELECT request_key FROM multi_update_receipts
			WHERE (response_data#>'{result,writes}') @> jsonb_build_array(jsonb_build_object('owner_id', $1::text))
			UNION
			SELECT r.request_key FROM unnest($2::varchar[]) AS character(id) JOIN multi_update_receipts r
			ON (r.response_data#>'{result,wallets}') @> jsonb_build_array(jsonb_build_object('character_id', character.id))
		) UPDATE multi_update_receipts r SET response_data = jsonb_set(jsonb_set(r.response_data, '{result,writes}', (
			SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.response_data#>'{result,writes}') = 'array'
			THEN r.response_data#>'{result,writes}' ELSE '[]'::jsonb END) WITH ORDINALITY AS writes(item, ord)
			WHERE item->>'owner_id' IS DISTINCT FROM $1)), '{result,wallets}', (
			SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
			FROM jsonb_array_elements(CASE WHEN jsonb_typeof(r.response_data#>'{result,wallets}') = 'array'
			THEN r.response_data#>'{result,wallets}' ELSE '[]'::jsonb END) WITH ORDINALITY AS wallets(item, ord)
			WHERE NOT COALESCE(item->>'character_id' = ANY($2::varchar[]), FALSE)))
			FROM targets WHERE targets.request_key = r.request_key`,
		`UPDATE operator_mutation_receipts r SET response_data = CASE
			WHEN r.response_data->>'account_id' = $1 OR r.response_data->>'character_id' = ANY($2::varchar[]) THEN '{}'::jsonb
			ELSE jsonb_set(r.response_data, '{applications}', (
				SELECT COALESCE(jsonb_agg(item ORDER BY ord), '[]'::jsonb)
				FROM jsonb_array_elements(NULLIF(r.response_data->'applications', 'null'::jsonb)) WITH ORDINALITY AS applications(item, ord)
				WHERE item->>'account_id' IS DISTINCT FROM $1)) END
			WHERE r.response_data->>'account_id' = $1 OR r.response_data->>'character_id' = ANY($2::varchar[])
			OR r.response_data->'applications' @> jsonb_build_array(jsonb_build_object('account_id', $1::text))`,
		`UPDATE audit_log SET details = '{}'::jsonb WHERE actor_id = $1
			OR (target = $1 AND action <> '` + deletePlayerAccountAction + `') OR target = ANY($2::varchar[])
			OR details->>'account_id' = $1 OR details->>'character_id' = ANY($2::varchar[])
			OR details->'change'->>'account_id' = $1 OR details->'change'->>'other_account_id' = $1
			OR details->'change'->'accounts' ? $1 OR details->'change'->>'character_id' = ANY($2::varchar[])`,
	}, account, characters)
}
