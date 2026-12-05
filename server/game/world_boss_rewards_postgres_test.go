package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/stamina"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresWorldBossLocksRosterAndRedeemsAtomically(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, visitor, guestSave := progressionFixture(t, store)
	_, late, _ := progressionFixture(t, store)
	ctx := t.Context()
	place := lootLocation{room: "boss-room-" + owner.ID, mapKey: save.WorldMode, worldID: save.WorldID, epoch: 42,
		member: RoomObservation{Mode: save.WorldMode, WorldID: save.WorldID, Personal: true,
			Actor: combat.WithView(netcode.ActorState{X: 5, Z: 10}, &combat.View{Health: 100, MaxHealth: 100})}}
	rules := exploration.Layout{Key: place.mapKey, BossRewards: []exploration.BossRewardRule{{
		Guard: 1, Radius: 1000, StaminaCost: 40,
		Cost: &exploration.BossRewardCost{Item: assets.ItemStack{Key: "boss-token", Quantity: 1},
			Currencies: assets.WalletAmounts{"boss-credit": 4}},
		Items: []exploration.Drop{{Item: "boss-material", Quantity: 2}, {Item: "boss-relic", Quantity: 1}},
	}}}
	kill := time.Now().UTC().Add(-5 * time.Minute).Truncate(time.Microsecond)
	batch := netcode.RoomEvents{Room: place.room, Epoch: place.epoch, Tick: 10, OccurredAt: kill,
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: owner.ID, State: netcode.MemberConnected},
			{Actor: 2, Principal: visitor.ID, State: netcode.MemberConnected},
			{Actor: 3, Principal: late.ID, State: netcode.MemberReserved},
		},
		Events: []netcode.WorldEvent{exploration.GuardDefeatAt(netcode.WorldEvent{Kind: 4, Target: combat.FirstGuardActor},
			netcode.SpatialPosition{X: 5, Z: 10}, 0, 1, []netcode.ActorID{1}, 1)}}
	rewards, err := rules.ResolveGuardRewards(batch, 4)
	if err != nil || len(rewards.Bosses) != 1 || len(rewards.Drops) != 0 {
		t.Fatalf("boss did not create a station outcome: %+v (%v)", rewards, err)
	}
	rewards.WorldID = place.worldID
	id := rewards.DefeatKey(combat.FirstGuardActor)
	var beforeOpening, deadline time.Time
	if err := store.DB().QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&beforeOpening); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, exploration.RecordBossRewardsTx(ctx, tx, rewards)
		}); err != nil {
			t.Fatal(err)
		}
		var current time.Time
		if err := store.DB().QueryRowContext(ctx, "SELECT expires_at FROM world_boss_rewards WHERE id=$1", id).Scan(&current); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			deadline = current
		} else if !deadline.Equal(current) {
			t.Fatal("replaying the defeat extended its reward window")
		}
	}
	var afterOpening time.Time
	if err := store.DB().QueryRowContext(ctx, "SELECT clock_timestamp()").Scan(&afterOpening); err != nil {
		t.Fatal(err)
	}
	if deadline.Before(beforeOpening.Add(time.Minute)) || deadline.After(afterOpening.Add(time.Minute)) {
		t.Fatalf("delayed settlement did not open a full reward window: %v", deadline)
	}
	readyAt := func() time.Time {
		t.Helper()
		var ready time.Time
		if err := store.DB().QueryRowContext(ctx, `SELECT ready_at FROM exploration_guard_refreshes WHERE world_id=$1
			AND map_key=$2 AND boss_reward_id=$3`, place.worldID, place.mapKey, id).Scan(&ready); err != nil {
			t.Fatal(err)
		}
		return ready
	}
	if expected := deadline.Add(exploration.BossRespawnDelay); !readyAt().Equal(expected) {
		t.Fatalf("the opening did not reserve a break until %v", expected)
	}
	claim := func(where lootLocation, account string) (exploration.BossRewardStation, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (exploration.BossRewardStation, error) {
			writer, err := backpack.LockTx(ctx, tx, account)
			if err != nil {
				return exploration.BossRewardStation{}, err
			}
			return s.claimBossRewardTx(ctx, tx, writer, where, account, id)
		})
	}
	if _, err := claim(place, late.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("a later arrival could redeem: %v", err)
	}
	reopened := place
	reopened.room = "reopened"
	reopened.epoch++
	wrong := reopened
	wrong.mapKey = "side-map"
	if _, err := claim(wrong, owner.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("another map could redeem: %v", err)
	}
	wrong.mapKey, wrong.worldID = reopened.mapKey, guestSave.WorldID
	if _, err := claim(wrong, owner.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("another world could redeem: %v", err)
	}
	adjust := func(account string, balance int64) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, "UPDATE player_stamina SET balance=$2,settled_at=clock_timestamp() WHERE account_id=$1",
			account, balance); err != nil {
			t.Fatal(err)
		}
	}
	adjust(owner.AccountID, 39)
	if _, err := claim(place, owner.AccountID); !errors.Is(err, stamina.ErrInsufficient) {
		t.Fatalf("insufficient stamina gave a reward: %v", err)
	}
	adjust(owner.AccountID, 300)
	far := place
	far.member.Actor.Y += 1_001
	if _, err := claim(far, owner.AccountID); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("claim from another height reached the reward point: %v", err)
	}
	wrongSpace := place
	wrongSpace.member.Actor.Space = 3
	if _, err := claim(wrongSpace, owner.AccountID); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("claim crossed spaces: %v", err)
	}
	defeated := place
	defeated.member.Actor = combat.WithView(place.member.Actor, &combat.View{Health: 0, MaxHealth: 100})
	if _, err := claim(defeated, owner.AccountID); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("a defeated claimant could use the reward point: %v", err)
	}
	originalLayout := s.layouts[place.mapKey]
	data, err := json.Marshal(originalLayout)
	if err != nil {
		t.Fatal(err)
	}
	var blockedLayout exploration.Layout
	if err := json.Unmarshal(data, &blockedLayout); err != nil {
		t.Fatal(err)
	}
	blockedLayout.Blockers = append(blockedLayout.Blockers, exploration.Rect{
		Min: exploration.Point{X: 50, Z: 5}, Max: exploration.Point{X: 60, Z: 15}})
	s.layouts[place.mapKey] = &blockedLayout
	blocked := place
	blocked.member.Actor.X = 100
	if _, err := claim(blocked, owner.AccountID); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("a claimant used the reward point through a wall: %v", err)
	}
	s.layouts[place.mapKey] = originalLayout
	if _, err := claim(place, owner.AccountID); !errors.Is(err, exploration.ErrBossRewardCost) {
		t.Fatalf("claim ignored the configured item and currency cost: %v", err)
	}
	if balance, err := stamina.ReadSnapshot(ctx, store.DB(), owner.AccountID); err != nil || balance.Balance != 300 {
		t.Fatalf("failed asset debit also charged stamina: %+v (%v)", balance, err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: "boss-relic", Quantity: assets.StackLimit}
	if err := bag.CreditReward(ctx, owner.ID, "test", "fill-bag", nil, full); err != nil {
		t.Fatal(err)
	}
	for _, character := range []string{owner.ID, visitor.ID} {
		if err := bag.CreditReward(ctx, character, "test", "fund-boss", rewards.Bosses[0].Reward.Cost.Currencies,
			rewards.Bosses[0].Reward.Cost.Item); err != nil {
			t.Fatal(err)
		}
	}
	first, err := claim(reopened, owner.AccountID)
	second, retry := claim(defeated, owner.AccountID)
	if err != nil || retry != nil || first.ClaimedAt == nil || second.ClaimedAt == nil || !first.ClaimedAt.Equal(*second.ClaimedAt) ||
		!first.ExpiresAt.Equal(deadline) || first.Position != (netcode.SpatialPosition{X: 5, Z: 10}) || first.Space != 0 ||
		first.Delivery == nil || second.Delivery == nil ||
		!reflect.DeepEqual(first.Delivery, second.Delivery) || len(first.Delivery.Mail) != 1 ||
		len(first.Delivery.Items) != 0 || len(first.Delivery.Mail[0].Attachments) != 2 ||
		first.Delivery.Mail[0].Attachments[0].Key != "boss-material" || first.Delivery.Mail[0].Attachments[1].Key != full.Key {
		t.Fatalf("receipt timing or replay failed: %+v (%v), %+v (%v)", first, err, second, retry)
	}
	if balance, err := stamina.ReadSnapshot(ctx, store.DB(), owner.AccountID); err != nil || balance.Balance != 260 {
		t.Fatalf("claim did not debit exactly once: %+v (%v)", balance, err)
	}
	if wallet, err := assets.ReadWallet(ctx, store.DB(), owner.ID); err != nil || wallet["boss-credit"] != 0 {
		t.Fatalf("claim left the configured currency cost uncharged: %+v (%v)", wallet, err)
	}
	if quantity, err := assets.ReadItemQuantity(ctx, store.DB(), owner.ID, "boss-token"); err != nil || quantity != 0 {
		t.Fatalf("claim left the exchange token uncharged: %d (%v)", quantity, err)
	}
	if !readyAt().Equal(deadline.Add(exploration.BossRespawnDelay)) {
		t.Fatal("the first claim shortened another player's claim window")
	}
	last, err := claim(place, visitor.AccountID)
	if err != nil {
		t.Fatalf("present non-contributor was excluded: %v", err)
	}
	if last.ClaimedAt == nil || !readyAt().Equal(last.ClaimedAt.Add(exploration.BossRespawnDelay)) {
		t.Fatalf("the final claim did not start the break: %+v", last)
	}
	mounts := []exploration.BossRespawnMount{{Room: reopened.room, World: place.worldID, Map: place.mapKey}}
	if ready, err := exploration.ReadyBossRespawns(ctx, store.DB(), mounts); err != nil || len(ready) != 0 {
		t.Fatalf("respawned immediately after the final reward: %+v (%v)", ready, err)
	}
	// Use a different defeat with the same room and roster to exercise
	// expiry while retaining the success receipts for the original defeat.
	claimedID := id
	rewards.Tick++
	rewards.OccurredAt = rewards.OccurredAt.Add(time.Second)
	id = rewards.DefeatKey(combat.FirstGuardActor)
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, exploration.RecordBossRewardsTx(ctx, tx, rewards)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE world_boss_rewards SET expires_at=clock_timestamp()-interval '1 second'
		WHERE id IN ($1,$2)`, claimedID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(place, visitor.AccountID); !errors.Is(err, exploration.ErrBossRewardExpired) {
		t.Fatalf("a closed station still accepted a new claim: %v", err)
	}
	if err := exploration.PruneBossRewards(ctx, s.Store.DB()); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(place, visitor.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("expired unclaimed station remained after maintenance: %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_guard_refreshes SET ready_at=clock_timestamp()-interval '1 second'
		WHERE world_id=$1 AND boss_reward_id=$2`, place.worldID, id); err != nil {
		t.Fatal(err)
	}
	ready, err := exploration.ReadyBossRespawns(ctx, store.DB(), mounts)
	if err != nil || len(ready) != 1 || ready[0].Defeat != rewards.Tick || ready[0].DefeatRoom != place.room {
		t.Fatalf("pruning the expired reward lost or misidentified its spawn release: %+v (%v)", ready, err)
	}
	id = claimedID
	if replay, err := claim(place, owner.AccountID); err != nil || replay.ClaimedAt == nil || !replay.ClaimedAt.Equal(*first.ClaimedAt) {
		t.Fatalf("expiry maintenance erased a completed receipt: %+v (%v)", replay, err)
	}
	for _, cost := range []int64{0, 40} {
		adjust(visitor.AccountID, 125)
		rewards.Tick++
		id = rewards.DefeatKey(combat.FirstGuardActor)
		rewards.Bosses[0].Reward.Cost = nil
		rewards.Bosses[0].Reward.StaminaCost = cost
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, exploration.RecordBossRewardsTx(ctx, tx, rewards)
		}); err != nil {
			t.Fatal(err)
		}
		if station, err := claim(place, visitor.AccountID); err != nil || station.Delivery == nil {
			t.Fatalf("claim with stamina cost %d required another asset: %+v (%v)", cost, station, err)
		}
		if balance, err := stamina.ReadSnapshot(ctx, store.DB(), visitor.AccountID); err != nil || balance.Balance != 125-cost {
			t.Fatalf("claim with stamina cost %d charged the wrong amount: %+v (%v)", cost, balance, err)
		}
	}
}
