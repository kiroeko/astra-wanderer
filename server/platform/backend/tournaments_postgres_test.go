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

	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/tournaments"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresTournamentWaitsForDurableResultsAndSettlesOnce(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 22*time.Second)
	defer cancel()
	create := func(role Role, name string) Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, role)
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
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(now)
	event, err := store.tournamentAdmin.Create(ctx, winner.AccountID, tournaments.Schedule{
		Mode: "tournament-" + rand.Text(), Name: "锦标赛验收", StartsAt: now.Add(-time.Minute), EndsAt: now.Add(3 * time.Second),
		RewardGold: 70, RewardItem: ItemStack{Key: "event-medal", Quantity: 2},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.tournamentPlayers.Enter(ctx, event.ID, winner.AccountID, winner.ID); err != nil {
		t.Fatal(err)
	}
	result := RoomReward{ID: rand.Text(), Source: "contest", CountWin: true, Room: rand.Text(), Epoch: 9, Tick: 100, Mode: event.Mode, Characters: []string{late.ID, winner.ID},
		Gold: 5, Item: ItemStack{Key: "battle-stamp", Quantity: 1}, OccurredAt: now.Add(time.Millisecond)}
	result, err = result.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	// Keep both jobs out of background workers while checking the close barrier.
	delay := func(job RoomReward) {
		t.Helper()
		data, err := json.Marshal(rewardIntent{FormatVersion: rewardIntentFormat, Data: &job})
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(data)
		if _, err := store.db.ExecContext(ctx, `INSERT INTO reward_outbox
			(result_id, mode_key, count_win, occurred_at, payload, payload_hash, retry_at)
			VALUES ($1, $2, $3, $4, $5, $6, statement_timestamp() + INTERVAL '1 minute')`,
			job.ID, job.Mode, job.CountWin, job.OccurredAt, data, digest[:]); err != nil {
			t.Fatal(err)
		}
	}
	delay(result)
	unranked := result
	unranked.ID = rand.Text()
	unranked.CountWin = false
	delay(unranked)
	defer store.db.ExecContext(ctx, "DELETE FROM reward_outbox WHERE result_id = $1", unranked.ID)
	at(now.Add(2 * time.Millisecond))
	if err := store.tournamentPlayers.Enter(ctx, event.ID, late.AccountID, late.ID); err != nil {
		t.Fatal(err)
	}
	at(event.EndsAt.Add(5 * time.Second))
	if err := store.tournamentSettlement.Settle(ctx, event.ID); err != nil {
		t.Fatal(err)
	}
	status, err := store.Tournaments.Get(ctx, event.ID)
	if err != nil || status.SettledAt != nil {
		t.Fatalf("closed before the committed victory could be delivered: %v %v", status, err)
	}
	if err := store.tournamentPlayers.Enter(ctx, event.ID, winner.AccountID, winner.ID); !errors.Is(err, tournaments.ErrConflict) {
		t.Fatalf("accepted an entry after the finish: %v", err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE reward_outbox SET retry_at = statement_timestamp() WHERE result_id = $1`, result.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyRoomReward(ctx, result); err != nil {
		t.Fatal(err)
	}
	page, err := store.Tournaments.Ranks(ctx, event.ID, "", 100)
	board := page.Ranks
	if err != nil || len(board) != 2 || board[0].Character != winner.ID || board[0].Wins != 1 || board[1].Wins != 0 {
		t.Fatalf("incorrect tournament scores: %v %v", board, err)
	}
	results := make(chan error, 2)
	for _, host := range []*Store{store, peer} {
		go func() { results <- host.tournamentSettlement.Sweep(ctx) }()
	}
	for range 2 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	assets, err := store.Inventory(ctx, winner.AccountID, winner.ID)
	if err != nil || assets.Currencies[GoldCurrency] != 75 || len(assets.Items) != 2 || assets.Items[1] != event.RewardItem {
		t.Fatalf("wrong championship payout: %v %v", assets, err)
	}
	var stillPending int
	if err := store.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM reward_outbox WHERE result_id = $1", unranked.ID).Scan(&stillPending); err != nil || stillPending != 1 {
		t.Fatalf("unranked pending payout disappeared during tournament close: %d (%v)", stillPending, err)
	}
	status, err = store.Tournaments.Get(ctx, event.ID)
	if err != nil || status.SettledAt == nil || status.Winner != winner.ID {
		t.Fatalf("missing final winner: %v %v", status, err)
	}
}
