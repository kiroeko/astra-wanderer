package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresAccountExportOwnedData(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()

	create := func(name, password, save string) (Account, Character) {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: name, Password: password, Email: strings.ToLower(rand.Text()) + "@example.test"}, Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{"pet":"`+save+`"}`))
		if err != nil {
			t.Fatal(err)
		}
		return account, character
	}
	write := func(query string, args ...any) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	password := rand.Text()
	owner, hero := create("Export owner", password, "owner-pet")
	peer, peerHero := create("Export peer", rand.Text(), "peer-pet")
	session, err := store.Login(ctx, owner.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	ownerProviderID, peerProviderID := "external-"+rand.Text(), "external-"+rand.Text()
	for _, entry := range []struct{ account, external string }{{owner.ID, ownerProviderID}, {peer.ID, peerProviderID}} {
		if err := store.linkPlatform(ctx, entry.account, "steam", entry.external); err != nil {
			t.Fatal(err)
		}
	}
	collection := StorageCollection{Key: "export-storage", ClientWritable: true}
	if _, err := store.PutStorageObject(ctx, collection, owner.ID, "hero-journal", "", json.RawMessage(`{"title":"owner-journal"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.PutStorageObject(ctx, collection, peer.ID, "hero-journal", "", json.RawMessage(`{"title":"peer-journal"}`)); err != nil {
		t.Fatal(err)
	}
	world, err := store.openWorld(ctx, owner.ID, "export-world", []byte(`{"visitor":"private-world-visitor"}`))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	mode := "export-" + rand.Text()
	reward := RoomReward{ID: rand.Text(), Source: "contest", Room: rand.Text(), Mode: mode, Epoch: 1, Tick: 10,
		Characters: []string{hero.ID}, Gold: 7, Item: ItemStack{Key: "owner-medal", Quantity: 3}, CountWin: true, OccurredAt: now}
	if err := store.ApplyRoomReward(ctx, reward); err != nil {
		t.Fatal(err)
	}
	tradeKey := rand.Text()
	offer, err := store.OfferTrade(ctx, owner.ID, hero.ID, peerHero.ID, tradeKey, ItemStack{Key: "owner-medal", Quantity: 1}, 2)
	if err != nil {
		t.Fatal(err)
	}
	write(`INSERT INTO item_stacks (character_id, item_key, quantity) VALUES ($1, 'peer-medal', 1)`, peerHero.ID)
	board := rand.Text()
	write(`INSERT INTO scoreboards (id, board_key, name, sort_order, score_rule) VALUES ($1, $1, 'Export', 'descending', 'replace')`, board)
	write(`INSERT INTO scoreboard_entries (board_id, window_id, participant_id, score, secondary_score, submissions)
		VALUES ($1, 18446744073709551615, $2, 3, 2, 1), ($1, 1, $3, 983245, 0, 1)`, board, hero.ID, peerHero.ID)

	first, second := owner.ID, peer.ID
	if first > second {
		first, second = second, first
	}
	write(`INSERT INTO friendships (first_id, second_id) VALUES ($1, $2)`, first, second)
	write(`INSERT INTO chat_messages (sender_id, scope, channel_key, client_id, body, edited_body, edited_at, removed_at)
		VALUES ($1, 'direct', 'export-conversation', 'owner-edit', 'superseded-owner-message', 'edited-owner-message', now(), NULL),
		($1, 'direct', 'export-conversation', 'owner-removed', 'removed-owner-message', NULL, NULL, now()),
		($2, 'direct', 'export-conversation', 'peer-message', 'private-peer-message', NULL, NULL, NULL)`, owner.ID, peer.ID)
	write(`INSERT INTO notifications (account_id, event_key, kind, body, deleted_at)
		VALUES ($1, 'owner-notice', 'export-test', '{"title":"visible-owner-notice"}', NULL),
		($1, 'deleted-notice', 'export-test', '{"title":"deleted-owner-notice"}', now()),
		($2, 'peer-notice', 'export-test', '{"title":"private-peer-notice"}', NULL)`, owner.ID, peer.ID)
	write(`INSERT INTO parties (id, leader_id, capacity) VALUES ($1, $2, 2)`, board, owner.ID)
	write(`INSERT INTO party_data_messages (party_id, sequence, sender_account_id, sender_session_id, op_code, payload)
		VALUES ($1, 1, $2, $4, 3, convert_to('owner-party-data', 'UTF8')),
		($1, 2, $3, 'peer-session-id', 4, convert_to('peer-party-data', 'UTF8'))`, board, owner.ID, peer.ID, session.SessionID)

	out, err := store.ExportAccount(ctx, owner.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out.FormatVersion != 1 || out.ExportedAt.IsZero() || out.Account.ID != owner.ID || out.Account.Email != owner.Email {
		t.Fatalf("wrong export profile or format: %+v", out.Account)
	}
	if len(out.Characters) != 1 || len(out.StorageObjects) != 1 || len(out.PlatformIdentities) != 1 ||
		len(out.RoomRewards) != 1 || len(out.Trades) != 1 || len(out.ScoreboardEntries) != 1 || len(out.Friends) != 1 ||
		len(out.Messages) != 2 || len(out.Notifications) != 2 || len(out.PartyData) != 1 {
		t.Fatal("one or more sections had the wrong number of owned rows")
	}
	archive, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	encoded := string(archive)
	for _, wanted := range []string{ownerProviderID, "owner-pet", "owner-journal", world.ID, "owner-medal", reward.ID, offer.ID,
		`"window_id":"18446744073709551615"`, peer.ID, "edited-owner-message", `"body":null`, "visible-owner-notice",
		`"data":null`, `"tournament_entries":[]`, base64.StdEncoding.EncodeToString([]byte("owner-party-data"))} {
		if !strings.Contains(encoded, wanted) {
			t.Errorf("export omitted %q", wanted)
		}
	}
	for _, forbidden := range []string{password, session.AccessToken, session.RefreshToken, session.SessionID, tradeKey,
		peer.Email, peerProviderID, "peer-pet", "peer-journal", "private-world-visitor", "peer-medal", `"score":983245`,
		"superseded-owner-message", "removed-owner-message", "private-peer-message", "deleted-owner-notice", "private-peer-notice",
		base64.StdEncoding.EncodeToString([]byte("peer-party-data")),
		`"sender_session_id"`, `"access_hash"`, `"password_hash"`, `"request_key"`, `"client_id"`} {
		if strings.Contains(encoded, forbidden) {
			t.Error("export contained a private credential, internal field or unowned value")
		}
	}

	write(`UPDATE accounts SET deletion_requested_at = statement_timestamp() WHERE id = $1`, owner.ID)
	if _, err := store.ExportAccount(ctx, owner.ID, nil); !errors.Is(err, ErrNotFound) {
		t.Fatalf("retiring account produced an export: %v", err)
	}
}

func TestPostgresAccountExportSnapshotAndLimits(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Snapshot before", Password: rand.Text(), Email: strings.ToLower(rand.Text()) + "@example.test"}, Player)
	if err != nil {
		t.Fatal(err)
	}
	readGame := func(ctx context.Context, tx *sql.Tx, accountID string) (json.RawMessage, error) {
		var name, isolation, readOnly string
		if err := tx.QueryRowContext(ctx, `SELECT display_name, current_setting('transaction_isolation'),
			current_setting('transaction_read_only') FROM accounts WHERE id = $1`, accountID).Scan(&name, &isolation, &readOnly); err != nil {
			return nil, err
		}
		if name != "Snapshot before" || isolation != "repeatable read" || readOnly != "on" {
			return nil, fmt.Errorf("game data saw %q in a %s transaction with read-only %s", name, isolation, readOnly)
		}
		return json.Marshal(name)
	}
	out, err := store.exportAccount(ctx, owner.ID, readGame, true, func(ctx context.Context, tx *sql.Tx) error {
		var name string
		if err := tx.QueryRowContext(ctx, `SELECT display_name FROM accounts WHERE id = $1`, owner.ID).Scan(&name); err != nil {
			return err
		}
		if name != "Snapshot before" {
			return fmt.Errorf("guard saw %q", name)
		}
		_, err := peer.db.ExecContext(ctx, `UPDATE accounts SET display_name = 'Snapshot after' WHERE id = $1`, owner.ID)
		return err
	})
	if err != nil || out.Account.DisplayName != "Snapshot before" || string(out.GameData) != `"Snapshot before"` {
		t.Fatalf("snapshot mismatch: profile %q, game %s, error %v", out.Account.DisplayName, out.GameData, err)
	}
	next, err := store.ExportAccount(ctx, owner.ID, nil)
	if err != nil || next.Account.DisplayName != "Snapshot after" {
		t.Fatalf("new export did not see the commit: profile %q, error %v", next.Account.DisplayName, err)
	}

	tx, err := store.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	query := `SELECT repeat('x', n) AS value FROM generate_series(1, 2) n WHERE $1::text <> '' ORDER BY n`
	for _, limit := range []struct{ rows, bytes int }{{rows: 1, bytes: 100}, {rows: 10, bytes: 1}, {rows: 10, bytes: 20}} {
		budget := identity.NewAccountExportBudget(limit.rows, limit.bytes)
		values, err := budget.ReadSection(ctx, tx, owner.ID, query)
		if !errors.Is(err, ErrAccountExportTooLarge) || values != nil {
			t.Fatalf("oversized section was served: %v, %v", values, err)
		}
	}
}
