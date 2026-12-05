package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresRetiredSettlementRetriesWhenDeletionStartsDuringRecipientQuery(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	db := store.DB()
	newPlayer := func(name string) backend.Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	first, departing := newPlayer("First recipient"), newPlayer("Second recipient")
	if first.ID > departing.ID {
		first, departing = departing, first
	}
	// The critical drop precedes the ordinary recipient query, so the timed
	// out attempt already has a boss completion and a drop to roll back.
	critical, err := store.CreateCharacter(ctx, first.AccountID, "Critical recipient", "vanguard", json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	const mapKey, encounterKey, epoch, tick = "forest", "sentinel", 2, 10
	source := directory.PersonalResultSource{World: rand.Text(), Room: rand.Text(), Host: "testhost",
		Mode: mapKey, Incarnation: rand.Text(), Recoverable: true}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO world_states (id,owner_id,mode_key,format_version,state_data,personal)
		VALUES ($1,$2,$3,1,'{}',true)`, source.World, departing.AccountID, source.Mode)
	exec(`INSERT INTO personal_world_visitors (world_id,account_id,can_edit) VALUES ($1,$2,false)`, source.World, first.AccountID)
	exec(`INSERT INTO room_result_retirements (room_id,world_id,mode_key,host_id,holder_incarnation,room_epoch,through_tick,pending_ordered_ticks)
		VALUES ($1,$2,$3,$4,$5,$6,$7,ARRAY[$7::bigint])`, source.Room, source.World, source.Mode, source.Host, source.Incarnation, epoch, tick)

	now := time.Now().UTC()
	ordinary := exploration.GuardRewards{
		Room: source.Room, WorldID: source.World, MapKey: source.Mode, Epoch: epoch, Tick: tick,
		OccurredAt: now, ExpiresAt: now.Add(time.Minute),
	}
	reward := exploration.Drop{Item: "ore", Quantity: 1}
	ordinary.Drops = []exploration.PersonalDrop{
		{ID: rand.Text(), Character: first.ID, Reward: reward, Guard: 1},
		{ID: rand.Text(), Character: departing.ID, Reward: reward, Guard: 1},
	}
	bossRewards := ordinary
	bossRewards.Drops = []exploration.PersonalDrop{{ID: rand.Text(), Character: critical.ID, Reward: reward, Guard: 2, Direct: true}}
	bossRewards.Defeats = []exploration.GuardDefeat{{Guard: 2, Contributors: []string{critical.ID}}}
	data, err := json.Marshal(personalExpeditionResult{Source: source, Ordinary: ordinary,
		Critical: []exploration.EncounterResult{{Key: encounterKey, Guard: 2, Rewards: bossRewards}}})
	if err != nil {
		t.Fatal(err)
	}
	message := outbox.Message{Kind: PersonalExpeditionOrderedResultKind, Version: 1,
		Key: source.Room + "/2/10", Scope: source.Room, Payload: data}
	service := &Service{Store: store}
	firstDelivery := make(chan error, 1)
	retry := make(chan struct{})
	resume := sync.OnceFunc(func() { close(retry) })
	initial := true
	journal, err := outbox.Open(filepath.Join(t.TempDir(), "effects.db"), map[string]outbox.Handler{
		message.Kind: func(work context.Context, message outbox.Message) error {
			if initial {
				initial = false
				err := service.PersistPersonalExpeditionResult(work, message)
				firstDelivery <- err
				return err
			}
			select {
			case <-retry:
				return service.PersistPersonalExpeditionResult(work, message)
			case <-work.Done():
				return work.Err()
			}
		},
	}, 3*time.Second, 16)
	if err != nil {
		t.Fatal(err)
	}
	defer journal.Close()
	defer resume()

	begin := func() (*sql.Tx, int) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		var pid int
		if err := tx.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		return tx, pid
	}
	gate, gatePID := begin()
	defer gate.Rollback()
	cleanup, cleanupPID := begin()
	defer cleanup.Rollback()
	if _, err := assets.LockCharacterTx(ctx, gate, first.ID); err != nil {
		t.Fatal(err)
	}
	waitForBlock := func(blocker, delivery int) int {
		t.Helper()
		for {
			var pid int
			err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT pid FROM pg_stat_activity WHERE datname = current_database()
				AND ($2::int = 0 OR pid = $2) AND $1 = ANY(pg_blocking_pids(pid)) LIMIT 1), 0)`, blocker, delivery).Scan(&pid)
			if err != nil {
				t.Fatal(err)
			}
			if pid != 0 {
				return pid
			}
			select {
			case err := <-firstDelivery:
				t.Fatalf("delivery finished before waiting on PostgreSQL backend %d: %v", blocker, err)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(2 * time.Millisecond):
			}
		}
	}
	if err := journal.Submit(ctx, message); err != nil {
		t.Fatal(err)
	}
	// The ordinary drop query locks recipients in ID order. By the time it
	// waits on the first recipient, its statement snapshot sees both accounts.
	deliveryPID := waitForBlock(gatePID, 0)
	exec(`UPDATE accounts SET deletion_requested_at=clock_timestamp() WHERE id=$1`, departing.AccountID)
	if err := identity.LockAccountPendingDeletionForUpdate(ctx, cleanup, departing.AccountID); err != nil {
		t.Fatal(err)
	}
	if _, err := assets.LockCharacterTx(ctx, cleanup, departing.ID); err != nil {
		t.Fatal(err)
	}
	if err := gate.Rollback(); err != nil {
		t.Fatal(err)
	}
	waitForBlock(cleanupPID, deliveryPID)
	select {
	case err := <-firstDelivery:
		if backend.SQLState(err) != "55P03" {
			t.Fatalf("stale recipient query did not hit the lock timeout: %v", err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Settlement has released its world lock. Model cleanup interrupted before
	// deleting the owned world, leaving the committed deletion marker in place.
	if saved, err := worlds.LockTx(ctx, cleanup, source.World); err != nil || saved.Revision != 1 {
		t.Fatalf("cleanup did not recover the pre-settlement world: %+v (%v)", saved, err)
	}
	if err := cleanup.Rollback(); err != nil {
		t.Fatal(err)
	}
	if !journal.PendingScope(source.Room) {
		t.Fatal("failed settlement was lost from the durable journal")
	}

	checkStored := func(wantRevision uint64, wantReceipts, wantDrops, wantPending int) {
		t.Helper()
		var revision uint64
		var projected bool
		var encounterReceipts, orderedReceipts, drops, eligibleDrops, awards, pending int
		err := db.QueryRowContext(ctx, `SELECT revision,
			COALESCE((state_data->'completed_encounters'->$3::text) ? $4::text, false),
			(SELECT count(*) FROM exploration_encounter_completions WHERE world_id=$1),
			(SELECT count(*) FROM room_ordered_result_receipts WHERE room_id=$2),
			(SELECT count(*) FROM exploration_drops WHERE world_id=$1),
			(SELECT count(*) FROM exploration_drops WHERE world_id=$1 AND id=$5 AND quantity=$6),
			(SELECT count(*) FROM exploration_encounter_awards r JOIN asset_ledger l ON l.receipt_id=r.id AND l.character_id=r.character_id
				AND l.source='encounter' AND (r.delivery#>>'{items,0,quantity}')::bigint=l.item_delta WHERE r.world_id=$1 AND r.id=$7),
			(SELECT cardinality(pending_ordered_ticks) FROM room_result_retirements WHERE room_id=$2)
			FROM world_states WHERE id=$1`, source.World, source.Room, mapKey, encounterKey,
			ordinary.Drops[0].ID, reward.Quantity, bossRewards.Drops[0].ID).
			Scan(&revision, &projected, &encounterReceipts, &orderedReceipts, &drops, &eligibleDrops, &awards, &pending)
		if err != nil || revision != wantRevision || projected != (wantReceipts > 0) ||
			encounterReceipts != wantReceipts || orderedReceipts != wantReceipts || drops != wantDrops ||
			eligibleDrops != wantDrops || awards != wantReceipts || pending != wantPending {
			t.Fatalf("unexpected settlement: revision=%d projected=%t encounter=%d ordered=%d drops=%d eligible=%d awards=%d pending=%d (%v)",
				revision, projected, encounterReceipts, orderedReceipts, drops, eligibleDrops, awards, pending, err)
		}
	}
	checkStored(1, 0, 0, 1)
	resume()
	if err := journal.WaitScope(ctx, source.Room); err != nil {
		t.Fatalf("journal did not retry the timed-out result: %v", err)
	}
	checkStored(2, 1, 1, 0)
	if err := service.PersistPersonalExpeditionResult(ctx, message); err != nil {
		t.Fatal(err)
	}
	checkStored(2, 1, 1, 0)
}
