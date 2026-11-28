package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestPostgresWalletBlockDoesNotHoldMatchScores(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(now)
	player, character := roomTestPlayer(t, ctx, store)
	event, err := store.createTournament(ctx, player.ID, TournamentSchedule{
		Mode: "score-and-pay-" + rand.Text(), Name: "Independent score", StartsAt: now.Add(-time.Minute),
		EndsAt: now.Add(30 * time.Second), RewardItem: ItemStack{Key: "champion-medal", Quantity: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.enterTournament(ctx, event.ID, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO wallets (character_id, currency_key, balance) VALUES ($1, 'gold', $2)`,
		character.ID, maxWalletBalance); err != nil {
		t.Fatal(err)
	}
	result := RoomReward{ID: rand.Text(), Source: "contest", CountWin: true, Room: rand.Text(),
		Mode: event.Mode, Epoch: 10, Tick: 1, Characters: []string{character.ID}, Gold: 1, OccurredAt: now.Add(time.Second)}
	at(result.OccurredAt)
	stagePostgresRankTestReward(t, ctx, store, result)
	if err := peer.settlePendingRewards(ctx); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected a blocked wallet payout: %v", err)
	}
	var scoreCommitted, assetsCommitted, queued bool
	if err := store.db.QueryRowContext(ctx, `SELECT score_committed_at IS NOT NULL, committed_at IS NOT NULL,
		EXISTS (SELECT 1 FROM reward_outbox WHERE result_id = $1) FROM room_reward_results WHERE id = $1`, result.ID).
		Scan(&scoreCommitted, &assetsCommitted, &queued); err != nil || !scoreCommitted || assetsCommitted || !queued {
		t.Fatalf("score=%t assets=%t queued=%t: %v", scoreCommitted, assetsCommitted, queued, err)
	}
	at(event.EndsAt.Add(5 * time.Second))
	if err := peer.settleTournament(ctx, event.ID); err != nil {
		t.Fatal(err)
	}
	finished, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, event.ID))
	if err != nil || finished.SettledAt == nil || finished.Winner != character.ID {
		t.Fatalf("wallet payout prevented valid championship: %+v, %v", finished, err)
	}
	board, err := store.TournamentBoard(ctx, event.ID, "", 50)
	if err != nil || len(board.Ranks) != 1 || board.Ranks[0].Wins != 1 || board.Ranks[0].AttemptsUsed != 1 {
		t.Fatalf("score was not committed exactly once: %+v, %v", board, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE wallets SET balance = balance - 2 WHERE character_id = $1 AND currency_key = 'gold'`,
		character.ID); err != nil {
		t.Fatal(err)
	}
	at(now.Add(time.Minute))
	if err := peer.settlePendingRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyRoomReward(ctx, result); err != nil {
		t.Fatal(err)
	}
	bag, err := peer.Inventory(ctx, player.ID, character.ID)
	if err != nil || bag.Currencies[GoldCurrency] != maxWalletBalance-1 || len(bag.Items) != 1 || bag.Items[0] != event.RewardItem {
		t.Fatalf("champion and recovered payout not delivered once: %+v, %v", bag, err)
	}
	wins, err := peer.Leaderboard(ctx, event.Mode, "", "", 10)
	if err != nil || len(wins.Entries) != 1 || wins.Entries[0].Wins != 1 {
		t.Fatalf("asset retry repeated mode score: %+v, %v", wins, err)
	}
}

func TestPostgresBlockedTournamentsYieldToIndependentSettlement(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(now)
	player, character := roomTestPlayer(t, ctx, store)
	mode := "close-fairness-" + rand.Text()
	var first Tournament
	for index := range 16 {
		event, err := store.createTournament(ctx, player.ID, TournamentSchedule{
			Mode: mode, Name: fmt.Sprintf("Blocked event %02d", index), StartsAt: now.Add(-time.Minute),
			EndsAt: now.Add(15*time.Second + time.Duration(index)*time.Millisecond), RewardGold: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			first = event
		}
	}
	unrelated, err := store.createTournament(ctx, player.ID, TournamentSchedule{
		Mode: mode, Name: "Independent score event", StartsAt: now.Add(-time.Minute),
		EndsAt: now.Add(16 * time.Second), RewardGold: 1, TournamentScoring: TournamentScoring{Scoring: TournamentScores},
	})
	if err != nil {
		t.Fatal(err)
	}
	result := RoomReward{ID: rand.Text(), Source: "contest", CountWin: true, Room: rand.Text(),
		Mode: mode, Epoch: 10, Tick: 1, Characters: []string{character.ID}, Gold: 1, OccurredAt: now.Add(time.Second)}
	stagePostgresRankTestReward(t, ctx, store, result)
	at(now.Add(22 * time.Second))
	for _, host := range []*Store{store, peer, store} {
		if err := host.settleTournaments(ctx); err != nil {
			t.Fatal(err)
		}
	}
	blocked, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, first.ID))
	if err != nil || blocked.SettledAt != nil {
		t.Fatalf("dependent event closed before score: %+v, %v", blocked, err)
	}
	finished, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, unrelated.ID))
	if err != nil || finished.SettledAt == nil {
		t.Fatalf("earlier events starved independent settlement: %+v, %v", finished, err)
	}
	if _, err := store.db.ExecContext(ctx, `DELETE FROM reward_outbox WHERE result_id = $1`, result.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresChampionshipPayoutCanRecoverAfterStandingCloses(t *testing.T) {
	store, peer := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	at := testPostgresRankClock(t, ctx, store, peer)
	at(now)
	player, character := roomTestPlayer(t, ctx, store)
	event, err := store.createTournament(ctx, player.ID, TournamentSchedule{
		Mode: "champion-" + rand.Text(), Name: "Champion payout", StartsAt: now.Add(-time.Minute),
		EndsAt: now.Add(20 * time.Second), RewardGold: 2, RewardItem: ItemStack{Key: "champion-ribbon", Quantity: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.enterTournament(ctx, event.ID, player.ID, character.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := peer.RecordTournamentAttempt(ctx, event.ID, character.ID, rand.Text(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `INSERT INTO wallets (character_id, currency_key, balance) VALUES ($1,'gold',$2)`,
		character.ID, maxWalletBalance); err != nil {
		t.Fatal(err)
	}
	at(event.EndsAt.Add(5 * time.Second))
	if err := peer.settleTournament(ctx, event.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.settlePendingRewards(ctx); !errors.Is(err, errRewardAssetCapacity) {
		t.Fatalf("championship payout should wait for wallet capacity: %v", err)
	}
	deliveryKey := tournamentRewardKey(event.ID)
	delivery, err := readRewardDelivery(ctx, peer.db, deliveryKey)
	if err != nil || delivery.Tournament != event.ID || delivery.Room != "" || delivery.Failure != "asset_capacity" {
		t.Fatalf("championship diagnostic: %+v, %v", delivery, err)
	}
	closed, err := scanTournament(store.db.QueryRowContext(ctx, `SELECT `+tournamentColumns+` FROM tournaments WHERE id = $1`, event.ID))
	if err != nil || closed.SettledAt == nil || closed.Winner != character.ID {
		t.Fatalf("winner depends on available wallet space: %+v, %v", closed, err)
	}
	bag, err := store.Inventory(ctx, player.ID, character.ID)
	if err != nil || len(bag.Items) != 0 {
		t.Fatalf("failed asset transaction granted the item: %+v, %v", bag, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE wallets SET balance = balance - 2 WHERE character_id = $1 AND currency_key = 'gold'`,
		character.ID); err != nil {
		t.Fatal(err)
	}
	at(event.EndsAt.Add(time.Minute))
	done := make(chan error, 2)
	for _, host := range []*Store{store, peer} {
		go func() { done <- host.settlePendingRewards(ctx) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if err := peer.settleTournament(ctx, event.ID); err != nil {
		t.Fatal(err)
	}
	bag, err = peer.Inventory(ctx, player.ID, character.ID)
	if err != nil || bag.Currencies[GoldCurrency] != maxWalletBalance || len(bag.Items) != 1 || bag.Items[0] != event.RewardItem {
		t.Fatalf("recovered championship prize should be issued once: %+v, %v", bag, err)
	}
	var ledger, notices int
	err = peer.db.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM asset_ledger WHERE source = 'tournament' AND receipt_id = $1),
		(SELECT COUNT(*) FROM notifications WHERE account_id = $2 AND event_key = 'tournament/' || $1)`, event.ID, player.ID).
		Scan(&ledger, &notices)
	if err != nil || ledger != 1 || notices != 1 {
		t.Fatalf("recovered prize ledger=%d notifications=%d: %v", ledger, notices, err)
	}
}
