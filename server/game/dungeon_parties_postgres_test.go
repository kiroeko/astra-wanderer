package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
)

func TestPostgresDungeonPartyReadsReadinessAfterLock(t *testing.T) {
	store := testStore(t)
	db := store.DB()
	_, host, save := progressionFixture(t, store)
	_, guest, _ := progressionFixture(t, store)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	party, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (dungeons.Party, error) {
		party, err := dungeons.CreatePartyTx(ctx, tx, dungeons.Party{ID: rand.Text(), Owner: host.AccountID, World: save.WorldID,
			SourceRoom: "fixture-room", SourceMap: "expedition", SourceEpoch: epochKey(1), Activity: "forest-trial", Entrance: "camp",
			Members: []dungeons.PartyMember{{Account: host.AccountID}, {Account: guest.AccountID}}}, "party-readiness", gameplayReplyWindow, nil)
		if err != nil {
			return dungeons.Party{}, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE dungeon_party_members SET accepted_at=statement_timestamp(),character_id=$3,ready_formation='{}'
			WHERE party_id=$1 AND account_id=$2`, party.ID, guest.AccountID, guest.ID)
		return party, err
	})
	if err != nil {
		t.Fatal(err)
	}
	withdraw, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer withdraw.Rollback()
	var locker int
	if err := withdraw.QueryRowContext(ctx, `SELECT pg_backend_pid() FROM dungeon_parties WHERE id=$1 FOR UPDATE`, party.ID).Scan(&locker); err != nil {
		t.Fatal(err)
	}
	if _, err := withdraw.ExecContext(ctx, `UPDATE dungeon_party_members SET character_id=NULL,ready_formation=NULL
		WHERE party_id=$1 AND account_id=$2`, party.ID, guest.AccountID); err != nil {
		t.Fatal(err)
	}
	type startResult struct {
		party dungeons.Party
		err   error
	}
	observed := make(chan startResult, 1)
	go func() {
		current, err := postgres.InTx(ctx, db, func(tx *sql.Tx) (dungeons.Party, error) {
			return dungeons.LockPartyTx(ctx, tx, party.ID, host.AccountID)
		})
		observed <- startResult{current, err}
	}()
	for {
		var blocked bool
		if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity
			WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, locker).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("start never waited for the pending withdrawal")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if err := withdraw.Commit(); err != nil {
		t.Fatal(err)
	}
	latest := <-observed
	if member := latest.party.Member(guest.AccountID); latest.err != nil || member.Account != guest.AccountID || member.Character != "" {
		t.Fatalf("start read the old ready member after waiting for withdrawal: %+v (%v)", member, latest.err)
	}
}
