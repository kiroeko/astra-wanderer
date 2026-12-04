package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoring"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/results"
)

func TestPostgresAccountPurgePreservesSharedState(t *testing.T) {
	store, ctx := testPostgresStore(t), t.Context()
	target := accountPurgeTestCharacter(t, store, "Departing")
	peer := accountPurgeTestCharacter(t, store, "Staying")
	for _, account := range []string{target.AccountID, peer.AccountID} {
		if _, err := store.PutSaveSlot(ctx, account, 0, "", json.RawMessage(`"fixture"`)); err != nil {
			t.Fatal(err)
		}
	}
	party, err := store.CreateParty(ctx, target.AccountID, 2)
	if err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, `INSERT INTO party_members (party_id, account_id, member_instance) VALUES ($1, $2, $3)`,
		party.ID, peer.AccountID, rand.Text())
	guild, err := store.Guilds.Create(ctx, target.AccountID, rand.Text(), true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Guilds.Join(ctx, guild.ID, peer.AccountID); err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, `INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body)
		VALUES ($1, 'guild', $3, 'one', 'remove'), ($2, 'guild', $3, 'two', 'keep')`, target.AccountID, peer.AccountID, guild.ID)
	if err := store.RequestFriend(ctx, target.AccountID, peer.AccountID); err != nil {
		t.Fatal(err)
	}
	if err := store.AcceptFriend(ctx, peer.AccountID, target.AccountID); err != nil {
		t.Fatal(err)
	}
	order := rand.Text()
	execAccountPurgeFixture(t, store, `INSERT INTO platform_purchases (provider_key, order_id, account_id, character_id,
		product_key, gold, item_key, quantity, amount, currency) VALUES ('fixture', $1, $2, $3, 'token', 10, '', 0, 50, 'USD')`,
		order, target.AccountID, target.ID)
	paidSubscription, unpaidSubscription := rand.Text(), rand.Text()
	execAccountPurgeFixture(t, store, `INSERT INTO platform_subscriptions (provider_key,subscription_id,account_id,
		product_key, external_owner_hash, currency,amount,entitlement,period_unit,period_count)
		VALUES ('fixture',$1,$3,'monthly',$4,'USD',50,'premium','month',1),
			('fixture',$2,$3,'monthly',$4,'USD',50,'premium','month',1)`,
		paidSubscription, unpaidSubscription, target.AccountID, make([]byte, 32))
	execAccountPurgeFixture(t, store, `INSERT INTO platform_subscription_payments
		(provider_key,transaction_id,subscription_id,state,period_start,period_end,updated_at)
		VALUES ('fixture',$1,$2,'paid',statement_timestamp()-interval '1 day',statement_timestamp()+interval '1 day',statement_timestamp())`,
		rand.Text(), paidSubscription)
	collection := StorageCollection{Key: "purge-" + rand.Text()}
	operation := MultiUpdateRequest{
		RequestKey: rand.Text(),
		Wallets: []WalletUpdate{
			{CharacterID: target.ID, Currency: GoldCurrency, Delta: 1},
			{CharacterID: target.ID, Currency: "former-gem", Delta: 5},
			{CharacterID: peer.ID, Currency: GoldCurrency, Delta: 2},
			{CharacterID: peer.ID, Currency: "staying-gem", Delta: 3},
		},
		Writes: []StorageWriteRequest{
			{Collection: collection, Owner: target.AccountID, Key: "write", Value: json.RawMessage(`{}`)},
			{Collection: collection, Owner: peer.AccountID, Key: "write", Value: json.RawMessage(`{}`)},
		},
	}
	if _, err := store.MultiUpdate(ctx, operation); err != nil {
		t.Fatal(err)
	}
	board, err := store.Scoreboards.Create(ctx, scoreboards.Definition{Key: rand.Text(), Name: "Fixture", Order: scoring.Descending, Rule: scoring.Replace})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Scoreboards.Submit(ctx, board.ID, target.ID, "score", 5, 0); err != nil {
		t.Fatal(err)
	}

	reward := RoomReward{ID: rand.Text(), Source: "fixture", Room: rand.Text(), Epoch: 1, Tick: 1, Mode: "fixture", Gold: 7,
		Characters: []string{target.ID, peer.ID}, OccurredAt: time.Now(), NotificationKind: "fixture_reward"}
	if err := store.stageRoomReward(ctx, reward); err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, target.AccountID)
	if _, err := store.ListSaveSlots(ctx, target.AccountID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted player's directory is visible before purge: %v", err)
	}
	if _, err := store.PutSaveSlot(ctx, target.AccountID, 63, "", json.RawMessage(`null`)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("a deleted player can write while purge is pending: %v", err)
	}
	purge := func(game AccountPurgeGameData) error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, store.accountDeletion(game, nil).PurgeTx(ctx, tx, target.AccountID)
		})
		return err
	}
	forced := errors.New("game cleanup failed")
	if err := purge(func(context.Context, *sql.Tx, string) error { return forced }); !errors.Is(err, forced) {
		t.Fatalf("game cleanup failure did not abort purge: %v", err)
	}
	var leader string
	if err := store.db.QueryRowContext(ctx, `SELECT leader_id FROM parties WHERE id = $1`, party.ID).Scan(&leader); err != nil || leader != target.AccountID {
		t.Fatalf("failure changed leader: %q, %v", leader, err)
	}
	if err := purge(nil); err != nil {
		t.Fatal(err)
	}
	var slots int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM account_save_slots WHERE owner_id = $1`, target.AccountID).
		Scan(&slots); err != nil || slots != 0 {
		t.Fatalf("purge retained %d account save slots: %v", slots, err)
	}
	if _, err := store.ReadSaveSlot(ctx, peer.AccountID, 0); err != nil {
		t.Fatalf("purge lost another account's save: %v", err)
	}
	var ownedParty, ownedGuild, remainingMessage string
	var removed, dedup bool
	err = store.db.QueryRowContext(ctx, `SELECT p.leader_id, g.owner_id,
		(SELECT string_agg(body, ',' ORDER BY id) FROM chat_messages WHERE scope = 'guild' AND channel_key = $2),
		NOT EXISTS (SELECT 1 FROM accounts WHERE id = $3) AND NOT EXISTS (SELECT 1 FROM characters WHERE id = $4)
		AND NOT EXISTS (SELECT 1 FROM notifications WHERE body->'data'->>'account_id' = $3)
		AND NOT EXISTS (SELECT 1 FROM friendships WHERE first_id = $3 OR second_id = $3),
		EXISTS (SELECT 1 FROM platform_purchases WHERE provider_key = 'fixture' AND order_id = $5)
		FROM parties p CROSS JOIN guilds g WHERE p.id = $1 AND g.id = $2`,
		party.ID, guild.ID, target.AccountID, target.ID, order).Scan(&ownedParty, &ownedGuild, &remainingMessage, &removed, &dedup)
	if err != nil || ownedParty != peer.AccountID || ownedGuild != peer.AccountID || remainingMessage != "keep" || !removed || !dedup {
		t.Fatalf("bad purge state party %q, guild %q, chat %q, removed %v, order reserved %v: %v",
			ownedParty, ownedGuild, remainingMessage, removed, dedup, err)
	}
	var detached, paymentRetained, unpaidPurged bool
	err = store.db.QueryRowContext(ctx, `SELECT
		EXISTS (SELECT 1 FROM platform_subscriptions WHERE subscription_id = $1 AND account_id='' AND octet_length(external_owner_hash)=0),
		EXISTS (SELECT 1 FROM platform_subscription_payments WHERE subscription_id = $1),
		NOT EXISTS (SELECT 1 FROM platform_subscriptions WHERE subscription_id = $2)`,
		paidSubscription, unpaidSubscription).Scan(&detached, &paymentRetained, &unpaidPurged)
	if err != nil || !detached || !paymentRetained || !unpaidPurged {
		t.Fatalf("unexpected subscription retention: detached %t, payment %t, unpaid purged %t (%v)",
			detached, paymentRetained, unpaidPurged, err)
	}
	got, err := store.MultiUpdate(ctx, operation)
	if err != nil || len(got.Wallets) != 2 || got.Wallets[0].CharacterID != peer.ID || got.Wallets[0].Current != 2 ||
		got.Wallets[1].CharacterID != peer.ID || got.Wallets[1].Current != 3 || len(got.Writes) != 1 || got.Writes[0].Owner != peer.AccountID {
		t.Fatalf("shared receipt did not preserve surviving payout: %+v, %v", got, err)
	}
	var departedBalances int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM wallets WHERE character_id = $1`, target.ID).
		Scan(&departedBalances); err != nil || departedBalances != 0 {
		t.Fatalf("purge kept %d departed currency balances: %v", departedBalances, err)
	}
	if _, err := store.Scoreboards.Submit(ctx, board.ID, target.ID, "score", 5, 0); !errors.Is(err, scoreboards.ErrNotFound) {
		t.Fatalf("deleted score was kept in the retry receipt: %v", err)
	}
	var pending results.RewardClaim
	if err := store.db.QueryRowContext(ctx, `SELECT result_id, payload, payload_hash FROM reward_outbox WHERE result_id = $1`,
		reward.ID).Scan(&pending.ID, &pending.Payload, &pending.PayloadHash); err != nil {
		t.Fatal(err)
	}
	if err := store.deliverReward(ctx, pending); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyRoomReward(ctx, reward); err != nil {
		t.Fatalf("original reward no longer retries: %v", err)
	}
	altered := reward
	altered.Characters = []string{peer.ID}
	if err := store.ApplyRoomReward(ctx, altered); !errors.Is(err, ErrConflict) {
		t.Fatalf("changed recipient set reused the result ID: %v", err)
	}
	altered.ID = rand.Text()
	altered.Characters = []string{peer.ID, rand.Text()}
	if err := store.ApplyRoomReward(ctx, altered); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unrecognized character was treated as deleted: %v", err)
	}
	if bag, err := store.Inventory(ctx, peer.AccountID, peer.ID); err != nil || bag.Currencies[GoldCurrency] != 9 || bag.Currencies["staying-gem"] != 3 {
		t.Fatalf("survivor did not receive reward exactly once: %+v, %v", bag, err)
	}
}

func TestPostgresAccountPurgeFencesMatchAllocationAndRequeuesPeers(t *testing.T) {
	store, ctx := testPostgresStore(t), t.Context()
	target := accountPurgeTestCharacter(t, store, "Departing")
	peer := accountPurgeTestCharacter(t, store, "Staying")
	batch := rand.Text()
	addTicket := func(character Character) string {
		t.Helper()
		id := rand.Text()
		data := matchmaking.TicketData{FormatVersion: 1, Leader: character.AccountID, Members: []admission.Member{{Account: character.AccountID, Character: character.ID}},
			Request: matchmaking.Request{Mode: "fixture", CharacterID: character.ID}, ConfirmationNext: "allocating",
			RoomPlan: &matchmaking.RoomPlan{RoomName: "stale proposal"}}
		payload, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		execAccountPurgeFixture(t, store, `INSERT INTO match_tickets (id, mode_key, batch_id, match_state, payload, expires_at)
			VALUES ($1, 'fixture', $2, 'allocating', $3, statement_timestamp() + INTERVAL '60 seconds')`, id, batch, payload)
		execAccountPurgeFixture(t, store, `INSERT INTO match_ticket_members (account_id, ticket_id, slot, confirmed_at)
			VALUES ($1, $2, 0, statement_timestamp())`, character.AccountID, id)
		return id
	}
	removed, remaining := addTicket(target), addTicket(peer)
	execAccountPurgeFixture(t, store, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, target.AccountID)
	purge := func(ctx context.Context) error {
		_, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, store.accountDeletion(nil, nil).PurgeTx(ctx, tx, target.AccountID)
		})
		return err
	}
	if err := purge(ctx); !errors.Is(err, ErrAccountDeletionPending) {
		t.Fatalf("active allocation was not fenced: %v", err)
	}
	execAccountPurgeFixture(t, store, `UPDATE match_tickets SET expires_at = statement_timestamp() - INTERVAL '1 second' WHERE id = $1`, removed)
	// The placement worker takes a mode gate before the shared matchmaking
	// gate. Purging an expired allocation must avoid the reverse lock wait.
	modeHolder, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer modeHolder.Rollback()
	if _, err := modeHolder.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, matchmaking.ModeGate("fixture")); err != nil {
		t.Fatal(err)
	}
	blocked, cancel := context.WithTimeout(ctx, 2*time.Second)
	err = purge(blocked)
	cancel()
	if !errors.Is(err, ErrAccountDeletionPending) {
		t.Fatalf("expired allocation bypassed or waited on the mode gate: %v", err)
	}
	if err := modeHolder.Rollback(); err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, `UPDATE match_tickets SET match_state = 'confirming',
		confirm_until = statement_timestamp() + INTERVAL '20 seconds', expires_at = statement_timestamp() + INTERVAL '60 seconds' WHERE batch_id = $1`, batch)
	if err := purge(ctx); err != nil {
		t.Fatal(err)
	}
	var state string
	var standalone, removedTicket, noVote bool
	var revision int64
	err = store.db.QueryRowContext(ctx, `SELECT t.match_state, t.batch_id IS NULL AND t.confirm_until IS NULL
		AND NOT (t.payload ?| ARRAY['confirmation_next_state', 'room_plan']), NOT EXISTS (SELECT 1 FROM match_tickets WHERE id = $1),
		m.confirmed_at IS NULL, COALESCE((SELECT revision FROM live_topics WHERE topic = $3), 0)
		FROM match_tickets t JOIN match_ticket_members m ON m.ticket_id = t.id WHERE t.id = $2`,
		removed, remaining, matchmaking.Topic(peer.AccountID)).Scan(&state, &standalone, &removedTicket, &noVote, &revision)
	if err != nil || state != "queued" || !standalone || !removedTicket || !noVote || revision != 1 {
		t.Fatalf("peer not returned to queue: state %q, independent %v, removed %v, vote reset %v, revision %d, %v",
			state, standalone, removedTicket, noVote, revision, err)
	}
}

func TestPostgresAccountPurgePreservesSurvivingMatchGrant(t *testing.T) {
	store, ctx := testPostgresStore(t), t.Context()
	target := accountPurgeTestCharacter(t, store, "Departing")
	peer := accountPurgeTestCharacter(t, store, "Staying")
	ticket, room := rand.Text(), rand.Text()
	expires := time.Now().Add(time.Minute).UTC().Truncate(time.Microsecond)
	view := roomdirectory.RoomView{ID: room, Owner: peer.AccountID}
	data := matchmaking.TicketData{FormatVersion: 1, Leader: target.AccountID,
		Members: []admission.Member{{Account: target.AccountID, Character: target.ID}, {Account: peer.AccountID, Character: peer.ID}},
		Request: matchmaking.Request{Mode: "fixture", CharacterID: target.ID},
		Grants: []admission.Grant{{Room: view, Character: target.ID, Ticket: "remove", ExpiresAt: expires},
			{Room: view, Character: peer.ID, Ticket: "keep", ExpiresAt: expires}}}
	payload, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	execAccountPurgeFixture(t, store, `INSERT INTO match_tickets (id, mode_key, match_state, payload, expires_at)
		VALUES ($1, 'fixture', 'matched', $2, $3)`, ticket, payload, expires)
	execAccountPurgeFixture(t, store, `INSERT INTO match_ticket_members (account_id, ticket_id, slot)
		VALUES ($1, $3, 0), ($2, $3, 1)`, target.AccountID, peer.AccountID, ticket)
	execAccountPurgeFixture(t, store, `UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, target.AccountID)
	if _, err := InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, store.accountDeletion(nil, nil).PurgeTx(ctx, tx, target.AccountID)
	}); err != nil {
		t.Fatal(err)
	}
	var slot int
	var body []byte
	err = store.db.QueryRowContext(ctx, `SELECT m.slot, t.payload FROM match_tickets t JOIN match_ticket_members m ON m.ticket_id = t.id
		WHERE t.id = $1 AND m.account_id = $2`, ticket, peer.AccountID).Scan(&slot, &body)
	if err != nil || slot != 0 {
		t.Fatalf("surviving grant moved to mismatched slot %d: %v", slot, err)
	}
	var actual matchmaking.TicketData
	if err := json.Unmarshal(body, &actual); err != nil || actual.Leader != peer.AccountID || actual.Request.CharacterID != peer.ID ||
		len(actual.Members) != 1 || actual.Members[0].Account != peer.AccountID || len(actual.Grants) != 1 || actual.Grants[0].Ticket != "keep" {
		t.Fatalf("surviving match grant lost or references removed account: %+v, %v", actual, err)
	}
}

func accountPurgeTestCharacter(t *testing.T, store *Store, name string) Character {
	t.Helper()
	ctx := t.Context()
	account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: name, Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	character, err := store.CreateCharacter(ctx, account.ID, name, "fixture", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	return character
}

func execAccountPurgeFixture(t *testing.T, store *Store, query string, args ...any) {
	t.Helper()
	if _, err := store.db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}
