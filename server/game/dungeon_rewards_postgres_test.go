package game

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresDungeonClaimsAreAtomicAndIdempotent(t *testing.T) {
	store := testStore(t)
	service, player, _ := progressionFixture(t, store)
	_, ghost, _ := progressionFixture(t, store)
	_, returning, _ := progressionFixture(t, store)
	ctx := t.Context()
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	token := assets.ItemStack{Key: "trial-token", Quantity: 1}
	if err := bag.CreditReward(ctx, player.ID, "fixture", rand.Text(), nil, token); err != nil {
		t.Fatal(err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
		writer, err := backpack.LockTx(ctx, tx, player.AccountID)
		if err != nil {
			return assets.Delivery{}, err
		}
		return writer.Deliver(ctx, assets.GoldCurrency, "fixture", "fill-dungeon-wallet", assets.RewardBundle{Currencies: assets.WalletBalances{"gold": math.MaxUint64}})
	}); err != nil {
		t.Fatal(err)
	}
	activity := Activity{Key: "trial-test", ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{
		Quota: &dungeons.Quota{Count: 1},
		Reward: &dungeons.Reward{Delivery: dungeons.RewardStation, Cost: &dungeons.Assets{Item: token}, StaminaCost: 40,
			Point: &dungeons.RewardPoint{Radius: 1000}, Grant: dungeons.Assets{Currencies: assets.WalletAmounts{"gold": 3}}},
	}}}
	batch := netcode.RoomEvents{Room: rand.Text(), Epoch: 42, Tick: 200, OccurredAt: time.Now().UTC(),
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: player.ID, State: netcode.MemberConnected},
			{Actor: 2, Principal: ghost.ID, State: netcode.MemberConnected},
			{Actor: 3, Principal: returning.ID, State: netcode.MemberReconnecting},
		}, Events: []netcode.WorldEvent{{Kind: combat.DungeonClearedEvent, ServerData: []byte("[1,3]")}}}
	commit := dungeons.ClearCommitter(service.PersistDungeonClear, activity.Key, activity.Dungeon)
	for range 2 {
		if err := commit(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	goals, err := objectives.Resolve([]objectives.Definition{{Key: "clear", Name: "Clear", Kind: objectives.Achievement,
		Event: objectives.DungeonCleared, Map: activity.Key, Target: 1000, Reward: []assets.ItemStack{{Key: "token", Quantity: 1}}}},
		assets.DefaultInventoryRules(), progression.MaxPlayerLevel, func(objectives.Definition) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []struct {
		account string
		count   int
	}{{player.AccountID, 1}, {ghost.AccountID, 0}, {returning.AccountID, 1}} {
		views, err := goals.Views(ctx, store.DB(), member.account, true, service.readObjectiveState)
		if err != nil || len(views) != 1 || views[0].Count != member.count {
			t.Fatalf("unexpected clear count for %s: %+v (%v)", member.account, views, err)
		}
	}
	if view, err := dungeons.ReadCompletion(ctx, store.DB(), batch.Room, activity.Key, batch.Epoch, returning.ID); err != nil ||
		view == nil || view.Reward == nil || view.Reward.Receipt != nil {
		t.Fatalf("clear did not grant the reconnecting seat a claim: %+v (%v)", view, err)
	}
	claim := func(profile characters.Profile, room string) (dungeons.RewardReceipt, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (dungeons.RewardReceipt, error) {
			writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, profile.AccountID, profile.ID)
			if err != nil {
				return dungeons.RewardReceipt{}, err
			}
			return service.claimDungeonRewardTx(ctx, tx, writer, activity, room, batch.Epoch, profile.AccountID, profile.ID,
				func(*dungeons.RewardPoint) bool { return true })
		})
	}
	if _, err := claim(ghost, batch.Room); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a ghost was eligible: %v", err)
	}
	// Reject the mail write after the exchange has spent both costs.
	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE asset_mail ADD CONSTRAINT reject_dungeon_fixture_mail CHECK (source <> 'dungeon-reward') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	_, failed := claim(player, batch.Room)
	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE asset_mail DROP CONSTRAINT reject_dungeon_fixture_mail`); err != nil {
		t.Fatal(err)
	}
	if failed == nil {
		t.Fatal("claim committed after the overflow mail insert failed")
	}
	var usage int
	if err := store.DB().QueryRowContext(ctx, "SELECT count(*) FROM dungeon_reward_usage WHERE account_id=$1", player.AccountID).Scan(&usage); err != nil || usage != 0 {
		t.Fatalf("a rejected claim consumed quota: %d (%v)", usage, err)
	}
	if balance, err := stamina.ReadSnapshot(ctx, store.DB(), player.AccountID); err != nil || balance.Balance != 300 {
		t.Fatalf("a rejected claim spent stamina: %+v (%v)", balance, err)
	}
	first, err := claim(player, batch.Room)
	second, again := claim(player, batch.Room)
	if err != nil || again != nil || first.ID == "" || second.ID != first.ID || !first.ClaimedAt.Equal(second.ClaimedAt) ||
		len(first.Delivery.Mail) != 1 || len(second.Delivery.Mail) != 1 || second.Delivery.Mail[0].ID != first.Delivery.Mail[0].ID ||
		len(first.Delivery.Mail[0].Attachments) != 1 || first.Delivery.Mail[0].Attachments[0].Quantity != 3 ||
		first.Delivery.Mail[0].ExpiresAt != nil {
		t.Fatalf("claim retry changed the receipt: %+v (%v) / %+v (%v)", first, err, second, again)
	}
	if balance, err := stamina.ReadSnapshot(ctx, store.DB(), player.AccountID); err != nil || balance.Balance != 260 || first.StaminaCost != 40 {
		t.Fatalf("stamina was not charged exactly once: %+v (%v)", balance, err)
	}
	batch.Tick++
	if err := commit(ctx, batch); !errors.Is(err, postgres.ErrConflict) {
		t.Fatalf("a different clear overwrote the result: %v", err)
	}
	batch.Room = rand.Text()
	if err := commit(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(player, batch.Room); !errors.Is(err, dungeons.ErrQuota) {
		t.Fatalf("a second run bypassed the same account quota: %v", err)
	}
}

func TestPostgresDungeonClaimClockHonorsActivityCutoff(t *testing.T) {
	store := testStore(t)
	service, player, _ := progressionFixture(t, store)
	at := time.Now().UTC().Truncate(time.Microsecond)
	schedule := &dungeons.Schedule{OpensAt: at.Add(-time.Hour), EndsAt: at.Add(time.Second), GraceSeconds: 20}
	if schedule.CloseAt().Sub(at) >= exploration.DungeonRewardSeconds*time.Second {
		t.Fatal("fixture cutoff would not shorten the reward window")
	}
	rule := &dungeons.Rule{Schedule: schedule, Reward: &dungeons.Reward{Delivery: dungeons.RewardStation,
		Point: &dungeons.RewardPoint{Radius: 1000}, Grant: dungeons.Assets{Currencies: assets.WalletAmounts{"gold": 1}}}}
	batch := netcode.RoomEvents{Room: rand.Text(), Epoch: 11, Tick: 10, OccurredAt: at,
		Members: []netcode.RoomMember{{Actor: 1, Principal: player.ID, State: netcode.MemberConnected}},
		Events:  []netcode.WorldEvent{{Kind: combat.DungeonClearedEvent, ServerData: []byte("[1]")}}}
	commit := dungeons.ClearCommitter(service.PersistDungeonClear, "trial-test", rule)
	for range 2 {
		if err := commit(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
		view, err := dungeons.ReadCompletion(t.Context(), store.DB(), batch.Room, "trial-test", batch.Epoch, player.ID)
		if err != nil || view == nil || view.Reward == nil || !view.ClaimUntil.Equal(schedule.CloseAt()) {
			t.Fatalf("the activity cutoff must bound a committed claim, including after replay: %+v (%v)", view, err)
		}
	}
}
