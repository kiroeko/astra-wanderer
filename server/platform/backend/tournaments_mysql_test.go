package backend

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestMySQLTournamentWaitsForDurableResultsAndSettlesOnce(t *testing.T) {
	store := testStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	create := func(role Role, name string) Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, strings.ToLower(rand.Text())+"@example.test", name, rand.Text(), role)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return character
	}
	winner, late := create(Admin, "赛事甲"), create(Player, "赛事乙")
	now := time.Now().UTC()
	event, err := store.createTournament(ctx, winner.AccountID, TournamentSchedule{
		Mode: "tournament-" + rand.Text(), Name: "锦标赛验收", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(3 * time.Second),
		RewardGold: 70, RewardItem: ItemStack{Key: "event-medal", Quantity: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.enterTournament(ctx, event.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatal(err)
	}
	result := RoomReward{ID: rand.Text(), Source: "contest", CountWin: true, Room: rand.Text(), Epoch: 9, Tick: 100, Mode: event.Mode, Characters: []string{late.ID, winner.ID},
		Gold: 5, Item: ItemStack{Key: "battle-stamp", Quantity: 1}, OccurredAt: time.Now().UTC()}
	result, err = result.normalized()
	if err != nil {
		t.Fatal(err)
	}
	// Keep both jobs out of background workers while checking the close barrier.
	delay := func(job RoomReward) {
		t.Helper()
		data, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: job})
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		if _, err := store.db.ExecContext(ctx, `INSERT INTO reward_outbox
			(result_id, mode_key, count_win, occurred_at, payload, payload_hash, retry_at)
			VALUES (?, ?, ?, ?, ?, ?, UTC_TIMESTAMP(6) + INTERVAL 1 MINUTE)`,
			job.ID, job.Mode, job.CountWin, job.OccurredAt, data, digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	delay(result)
	unranked := result
	unranked.ID = rand.Text()
	unranked.CountWin = false
	delay(unranked)
	defer store.db.ExecContext(ctx, "DELETE FROM reward_outbox WHERE result_id = ?", unranked.ID)
	time.Sleep(10 * time.Millisecond)
	if err := store.enterTournament(ctx, event.ID, late.AccountID, late.ID); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(time.Until(event.EndsAt.Add(5100 * time.Millisecond)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := store.settleTournament(ctx, event.ID); err != nil {
		t.Fatal(err)
	}
	status, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = ?`, event.ID))
	if err != nil || status.SettledAt != nil {
		t.Fatalf("closed before the committed victory could be delivered: %v %v", status, err)
	}
	if err := store.enterTournament(ctx, event.ID, winner.AccountID, winner.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("accepted an entry after the finish: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = UTC_TIMESTAMP(6) WHERE result_id = ?`, result.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyRoomReward(ctx, result); err != nil {
		t.Fatal(err)
	}
	board, err := store.tournamentBoard(ctx, event.ID)
	if err != nil || len(board) != 2 || board[0].Character != winner.ID || board[0].Wins != 1 || board[1].Wins != 0 {
		t.Fatalf("incorrect tournament scores: %v %v", board, err)
	}
	results := make(chan error, 2)
	for range 2 {
		go func() { results <- store.settleTournaments(ctx) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	assets, err := store.Inventory(ctx, winner.AccountID, winner.ID)
	if err != nil || assets.Gold != 75 || len(assets.Items) != 2 || assets.Items[1] != event.RewardItem {
		t.Fatalf("wrong championship payout: %v %v", assets, err)
	}
	var stillPending int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM reward_outbox WHERE result_id = ?", unranked.ID).Scan(&stillPending); err != nil || stillPending != 1 {
		t.Fatalf("unranked pending payout disappeared during tournament close: %d (%v)", stillPending, err)
	}
	status, err = scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = ?`, event.ID))
	if err != nil || status.SettledAt == nil || status.Winner != winner.ID {
		t.Fatalf("missing final winner: %v %v", status, err)
	}
}
