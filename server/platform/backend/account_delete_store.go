package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/liveops/announcements"
)

// ErrAccountDeletionPending tells the durable worker to retry after room and
// match activity has settled. The account stays inaccessible while it waits.
var ErrAccountDeletionPending = errors.New("account deletion is waiting for active room or match work")

// purgeAccountData runs in the transaction that completes the durable request.
// Authentication and room eviction have already run. Locks below keep writes
// that raced with revocation from recreating data after the purge.
func purgeAccountData(ctx context.Context, tx *sql.Tx, account string, game AccountPurgeGameData) error {
	if err := waitForAccountMatchGate(ctx, tx); err != nil {
		return err
	}
	// Tournament settlement and reward application lock tournaments before
	// accounts and characters. Take the same ordering for affected rounds.
	if _, err := tx.ExecContext(ctx, `SELECT t.id FROM tournaments t WHERE EXISTS (
		SELECT 1 FROM tournament_entries e JOIN characters c ON c.id = e.character_id
		WHERE e.tournament_id = t.id AND c.account_id = $1
	) OR t.winner_id IN (SELECT id FROM characters WHERE account_id = $1) ORDER BY t.id FOR UPDATE`, account); err != nil {
		return err
	}
	var locked string
	err := tx.QueryRowContext(ctx, `SELECT id FROM accounts WHERE id = $1 AND deletion_requested_at IS NOT NULL FOR UPDATE`, account).Scan(&locked)
	if IsMissing(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM characters WHERE account_id = $1 ORDER BY id FOR UPDATE`, account)
	if err != nil {
		return err
	}
	var characters []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		characters = append(characters, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := checkAccountRoomsReleased(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account rooms: %w", err)
	}
	if err := purgeAccountMatches(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account matches: %w", err)
	}
	if err := purgeAccountParty(ctx, tx, account); err != nil {
		return fmt.Errorf("purge account party: %w", err)
	}
	if err := purgeAccountGuild(ctx, tx, account); err != nil {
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
	return execDeletionQueries(ctx, tx, []string{
		`DELETE FROM account_notes WHERE account_id = $1 OR author_id = $1`,
		`DELETE FROM operator_invitations WHERE inviter_id = $1`,
		`DELETE FROM password_resets WHERE account_id = $1`,
		`DELETE FROM platform_identities WHERE account_id = $1`,
		`DELETE FROM auth_sessions WHERE account_id = $1`,
		`DELETE FROM world_states WHERE owner_id = $1`,
		`DELETE FROM characters WHERE account_id = $1`,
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

func waitForAccountMatchGate(ctx context.Context, tx *sql.Tx) error {
	// Queue briefly before taking any account locks. Repeated try-locks can
	// otherwise collide with the scheduler's periodic maintenance indefinitely.
	wait, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	_, err := tx.ExecContext(wait, `SELECT pg_advisory_xact_lock($1)`, matchGateKey)
	if err != nil && errors.Is(wait.Err(), context.DeadlineExceeded) && ctx.Err() == nil {
		return ErrAccountDeletionPending
	}
	return err
}

func lockDeletionMatchGate(ctx context.Context, tx *sql.Tx, key int64) error {
	// Match placement may hold its mode gate while waiting for the shared
	// gate. Once we hold the shared gate, never wait for a mode gate.
	var acquired bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&acquired); err != nil {
		return err
	}
	if !acquired {
		return ErrAccountDeletionPending
	}
	return nil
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

type deletionMatchTicket struct {
	id, state, mode, batch string
	active                 bool
	payload                []byte
	ownedRoom              bool
}

func purgeAccountMatches(ctx context.Context, tx *sql.Tx, account string) error {
	rows, err := tx.QueryContext(ctx, `SELECT t.id, t.match_state, t.mode_key, COALESCE(t.batch_id, ''),
		t.expires_at > statement_timestamp(), t.payload, COALESCE(t.payload->'grants' @> deleted.grant, FALSE)
		FROM match_tickets t CROSS JOIN (
			SELECT jsonb_build_array(jsonb_build_object('room', jsonb_build_object('owner', $1::text))) AS grant
		) deleted WHERE t.payload->>'leader' = $1 OR t.payload->'grants' @> deleted.grant
		OR t.payload->'members' @> jsonb_build_array(jsonb_build_object('account_id', $1::text))
		OR EXISTS (SELECT 1 FROM match_ticket_members m WHERE m.account_id = $1 AND m.ticket_id = t.id)
		ORDER BY t.id FOR UPDATE OF t`, account)
	if err != nil {
		return err
	}
	var tickets []deletionMatchTicket
	for rows.Next() {
		var ticket deletionMatchTicket
		if err := rows.Scan(&ticket.id, &ticket.state, &ticket.mode, &ticket.batch, &ticket.active, &ticket.payload, &ticket.ownedRoom); err != nil {
			rows.Close()
			return err
		}
		tickets = append(tickets, ticket)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, ticket := range tickets {
		if err := removeAccountMatchTicket(ctx, tx, account, ticket); err != nil {
			return err
		}
	}
	_, err = tx.ExecContext(ctx, `UPDATE match_tickets SET payload = payload - 'confirmation_declined_by'
		WHERE payload->>'confirmation_declined_by' = $1`, account)
	return err
}

func removeAccountMatchTicket(ctx context.Context, tx *sql.Tx, account string, ticket deletionMatchTicket) error {
	switch ticket.state {
	case "allocating":
		if ticket.active {
			return ErrAccountDeletionPending
		}
		// An expired allocation may still be issuing reservations. The mode
		// gate is nonblocking because its holder can also need the shared gate.
		if err := lockDeletionMatchGate(ctx, tx, matchModeGate(ticket.mode)); err != nil {
			return err
		}
	case "matched":
		if ticket.active && !ticket.ownedRoom {
			kept, err := removeAccountMatchGrant(ctx, tx, account, ticket)
			if err != nil || kept {
				return err
			}
		}
	}
	if err := markDeletionMatchChanges(ctx, tx, ticket.id, ticket.batch, ticket.state); err != nil {
		return err
	}
	switch ticket.state {
	case "confirming", "preparing":
		if err := resetConfirmationVotes(ctx, tx, ticket.batch, ticket.state); err != nil {
			return err
		}
		// Tickets with a now-invalid roster will be removed. Unaffected peers
		// can return to their original queue position without placing again.
		if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'queued', batch_id = NULL,
			payload = payload - 'confirmation_next_state' - 'room_plan', confirm_until = NULL, retry_at = statement_timestamp()
			WHERE batch_id = $1 AND match_state = $2 AND id <> $3`, ticket.batch, ticket.state, ticket.id); err != nil {
			return err
		}
	case "allocating":
		if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET match_state = 'failed' WHERE batch_id = $1 AND match_state = 'allocating'`, ticket.batch); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM match_tickets WHERE id = $1`, ticket.id)
	return err
}

func markDeletionMatchChanges(ctx context.Context, tx *sql.Tx, id, batch, state string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO live_topics (topic)
		SELECT 'match:' || m.account_id FROM match_ticket_members m JOIN match_tickets t ON t.id = m.ticket_id
		WHERE t.id = $1 OR (t.batch_id = $2 AND t.match_state = $3 AND $3 IN ('confirming', 'preparing', 'allocating'))
		ORDER BY m.account_id ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, id, batch, state)
	return err
}

func removeAccountMatchGrant(ctx context.Context, tx *sql.Tx, account string, ticket deletionMatchTicket) (bool, error) {
	var data matchData
	if err := json.Unmarshal(ticket.payload, &data); err != nil {
		return false, err
	}
	if len(data.Grants) != len(data.Members) {
		return false, errors.New("invalid stored matchmaking grants")
	}
	slot := -1
	for i, member := range data.Members {
		if member.Account == account {
			slot = i
			break
		}
	}
	if slot < 0 || len(data.Members) == 1 {
		return false, nil
	}
	data.Members = append(data.Members[:slot], data.Members[slot+1:]...)
	data.Grants = append(data.Grants[:slot], data.Grants[slot+1:]...)
	if data.Leader == account {
		data.Leader = data.Members[0].Account
		data.Request = MatchRequest{Mode: data.Request.Mode, PartyID: data.Request.PartyID, RoomID: data.Request.RoomID,
			CharacterID: data.Members[0].Character}
		data.RoomPlan = nil
		data.LowLevel, data.HighLevel = 0, 0
	}
	body, err := json.Marshal(data)
	if err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE match_tickets SET payload = $2 WHERE id = $1`, ticket.id, body); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM match_ticket_members WHERE ticket_id = $1 AND account_id = $2`, ticket.id, account); err != nil {
		return false, err
	}
	// The unique (ticket, slot) index sees each update immediately. Shift
	// slots into the new gap in ascending order, without recreating any seat.
	for next := slot; next < len(data.Members); next++ {
		if _, err := tx.ExecContext(ctx, `UPDATE match_ticket_members SET slot = $2 WHERE ticket_id = $1 AND slot = $2 + 1`, ticket.id, next); err != nil {
			return false, err
		}
	}
	return true, markDeletionMatchChanges(ctx, tx, ticket.id, "", "matched")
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

func purgeAccountGuild(ctx context.Context, tx *sql.Tx, account string) error {
	var guild, owner string
	err := tx.QueryRowContext(ctx, `SELECT g.id, g.owner_id FROM guilds g JOIN guild_members m ON m.guild_id = g.id
		WHERE m.account_id = $1 FOR UPDATE OF g`, account).Scan(&guild, &owner)
	if err != nil && !IsMissing(err) {
		return err
	}
	if guild != "" {
		if err := removeAccountGuildMember(ctx, tx, guild, owner, account); err != nil {
			return err
		}
	}
	return execDeletionQueries(ctx, tx, []string{
		`DELETE FROM guild_invites WHERE account_id = $1`,
		`DELETE FROM guild_applications WHERE account_id = $1`,
		`DELETE FROM guild_bans WHERE account_id = $1`,
	}, account)
}

func removeAccountGuildMember(ctx context.Context, tx *sql.Tx, guild, owner, account string) error {
	if owner == account {
		var successor string
		err := tx.QueryRowContext(ctx, `SELECT account_id FROM guild_members WHERE guild_id = $1 AND account_id <> $2
			ORDER BY (member_role = 'officer') DESC, joined_at, account_id LIMIT 1`, guild, account).Scan(&successor)
		if IsMissing(err) {
			return deleteGuild(ctx, tx, guild)
		}
		if err != nil {
			return err
		}
		if err := applyOperatorGuildTransfer(ctx, tx, guild, owner, successor); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM guild_members WHERE guild_id = $1 AND account_id = $2`, guild, account); err != nil {
		return err
	}
	if owner == account {
		// The transfer already published the guild revision in this transaction.
		return nil
	}
	return markGuildMembershipChanged(ctx, tx, guild)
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
		`DELETE FROM friend_requests WHERE sender_id = $1 OR target_id = $1`,
		`DELETE FROM friendships WHERE first_id = $1 OR second_id = $1`,
		`DELETE FROM account_blocks WHERE blocker_id = $1 OR target_id = $1`,
	}, account); err != nil {
		return err
	}
	if err := announcements.DeleteRecipient(ctx, tx, account); err != nil {
		return err
	}
	// Social notices can copy the sender's name into another inbox. Trade
	// notices refer to an offer that is about to disappear. Other players'
	// unrelated messages and notifications remain theirs.
	_, err := tx.ExecContext(ctx, `WITH removed AS (
		DELETE FROM notifications WHERE account_id = $1 OR (
			kind IN ('friend_request', 'friend_accepted', 'direct_message', 'party_invite', 'party_join_request',
				'party_join_accepted', 'party_join_rejected', 'guild_invite', 'guild_application')
			AND (body->'data'->>'account_id' = $1 OR body->'data'->>'from' = $1)
		) OR (kind = 'trade_offer' AND EXISTS (SELECT 1 FROM trade_offers o
			WHERE o.id = body->'data'->>'trade_id' AND (o.seller_id = ANY($2::varchar[]) OR o.buyer_id = ANY($2::varchar[]))))
		RETURNING account_id
	) INSERT INTO live_topics (topic) SELECT DISTINCT 'inbox:' || account_id FROM removed WHERE account_id <> $1 ORDER BY 1
	ON CONFLICT (topic) DO UPDATE SET revision = live_topics.revision + 1`, account, characters)
	return err
}

func purgeAccountEconomy(ctx context.Context, tx *sql.Tx, account string, characters []string) error {
	// Keep provider/order purchase receipts and reward result digests. Neither
	// deleting a recipient nor recreating a login can make a payout reusable.
	if err := execDeletionQueries(ctx, tx, []string{
		`DELETE FROM wallets WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM item_stacks WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM room_reward_receipts WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM operator_grants WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM asset_ledger WHERE character_id = ANY($1::varchar[])`,
		`DELETE FROM trade_offers WHERE seller_id = ANY($1::varchar[]) OR buyer_id = ANY($1::varchar[])`,
		`DELETE FROM leaderboard_scores WHERE character_id = ANY($1::varchar[])`,
		`WITH removed AS (DELETE FROM tournament_entries WHERE character_id = ANY($1::varchar[]) RETURNING tournament_id),
			counts AS (SELECT tournament_id, COUNT(*) AS removed_count FROM removed GROUP BY tournament_id)
			UPDATE tournaments t SET entrant_count = entrant_count - counts.removed_count FROM counts WHERE t.id = counts.tournament_id`,
		`UPDATE tournaments SET winner_id = NULL WHERE winner_id = ANY($1::varchar[])`,
		`INSERT INTO deleted_characters (id) SELECT unnest($1::varchar[]) ON CONFLICT (id) DO NOTHING`,
	}, characters); err != nil {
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
