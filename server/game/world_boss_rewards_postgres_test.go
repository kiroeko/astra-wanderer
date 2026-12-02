package game

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresWorldBossLocksRosterAndRedeemsAtomically(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, visitor, _ := progressionFixture(t, store)
	_, late, _ := progressionFixture(t, store)
	ctx := t.Context()
	place := lootLocation{room: "boss-room-" + owner.ID, mapKey: save.WorldMode, worldID: save.WorldID, epoch: 42}
	rules := exploration.Layout{Key: place.mapKey, BossRewards: []exploration.BossRewardRule{{
		Guard: 1, Radius: 1000, StaminaCost: 40,
		Items: []exploration.Drop{{Item: "boss-material", Quantity: 2}, {Item: "boss-relic", Quantity: 1}},
	}}}
	kill := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	batch := netcode.RoomEvents{Room: place.room, Epoch: place.epoch, Tick: 10, OccurredAt: kill,
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: owner.ID, State: netcode.MemberConnected},
			{Actor: 2, Principal: visitor.ID, State: netcode.MemberConnected},
			{Actor: 3, Principal: late.ID, State: netcode.MemberReserved},
		},
		Events: []netcode.WorldEvent{exploration.GuardDefeatAt(netcode.WorldEvent{Kind: 4, Target: combat.FirstGuardActor},
			netcode.SpatialPosition{X: 5, Y: 123, Z: 10}, 2, 1, []netcode.ActorID{1}, 1)}}
	rewards, err := rules.ResolveGuardRewards(batch, 4)
	if err != nil || len(rewards.Bosses) != 1 || len(rewards.Drops) != 0 {
		t.Fatalf("boss did not create a station outcome: %+v (%v)", rewards, err)
	}
	rewards.WorldID = place.worldID
	id := rewards.DefeatKey(combat.FirstGuardActor)
	for range 2 {
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, stageBossRewards(ctx, tx, rewards)
		}); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(where lootLocation, account string) (BossRewardStation, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (BossRewardStation, error) {
			writer, err := lockPlayerBackpack(ctx, tx, account)
			if err != nil {
				return BossRewardStation{}, err
			}
			return s.claimBossRewardTx(ctx, tx, writer, where, account, id, func(station BossRewardStation) bool {
				return station.Position.Y == 123 && station.Space == 2
			})
		})
	}
	if _, err := claim(place, late.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("a later arrival could redeem: %v", err)
	}
	wrongRoom := place
	wrongRoom.epoch++
	if _, err := claim(wrongRoom, owner.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("another instance could redeem: %v", err)
	}
	adjust := func(account string, balance int64) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, "UPDATE player_stamina SET balance=$2,settled_at=clock_timestamp() WHERE account_id=$1",
			account, balance); err != nil {
			t.Fatal(err)
		}
	}
	adjust(owner.AccountID, 39)
	if _, err := claim(place, owner.AccountID); !errors.Is(err, errStaminaInsufficient) {
		t.Fatalf("insufficient stamina gave a reward: %v", err)
	}
	adjust(owner.AccountID, 300)
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: "boss-relic", Quantity: assets.MaxWalletBalance}
	if err := bag.CreditReward(ctx, owner.ID, "test", "fill-bag", nil, full); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(place, owner.AccountID); !errors.Is(err, assets.ErrInventoryLimit) {
		t.Fatalf("a partial reward did not roll back: %v", err)
	}
	var material, balance int64
	err = store.DB().QueryRowContext(ctx, `SELECT COALESCE((SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key='boss-material'),0),
		(SELECT balance FROM player_stamina WHERE account_id=$2)`, owner.ID, owner.AccountID).Scan(&material, &balance)
	if err != nil || material != 0 || balance != 300 {
		t.Fatalf("partial reward left material or stamina changes: %d %d (%v)", material, balance, err)
	}
	if spent, err := bag.Spend(ctx, owner.ID, "test", "clear-bag", nil, full); err != nil || !spent {
		t.Fatalf("could not free space: %t (%v)", spent, err)
	}
	first, err := claim(place, owner.AccountID)
	second, retry := claim(place, owner.AccountID)
	if err != nil || retry != nil || first.ClaimedAt == nil || second.ClaimedAt == nil || !first.ClaimedAt.Equal(*second.ClaimedAt) ||
		!first.ExpiresAt.Equal(kill.Add(3*time.Minute)) {
		t.Fatalf("receipt timing or replay failed: %+v (%v), %+v (%v)", first, err, second, retry)
	}
	if stamina, _, err := readStamina(ctx, store.DB(), owner.AccountID, false); err != nil || stamina.Balance != 260 {
		t.Fatalf("claim did not debit exactly once: %+v (%v)", stamina, err)
	}
	if _, err := claim(place, visitor.AccountID); err != nil {
		t.Fatalf("present non-contributor was excluded: %v", err)
	}
	// Use a different defeat with the same room and roster to exercise
	// expiry while retaining the success receipts for the original defeat.
	claimedID := id
	rewards.Tick++
	id = rewards.DefeatKey(combat.FirstGuardActor)
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, stageBossRewards(ctx, tx, rewards)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE world_boss_rewards SET expires_at=clock_timestamp()-interval '1 second'
		WHERE id IN ($1,$2)`, claimedID, id); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(place, visitor.AccountID); !errors.Is(err, errBossRewardExpired) {
		t.Fatalf("a closed station still accepted a new claim: %v", err)
	}
	if err := s.pruneBossRewards(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(place, visitor.AccountID); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("expired unclaimed station remained after maintenance: %v", err)
	}
	id = claimedID
	if replay, err := claim(place, owner.AccountID); err != nil || replay.ClaimedAt == nil || !replay.ClaimedAt.Equal(*first.ClaimedAt) {
		t.Fatalf("expiry maintenance erased a completed receipt: %+v (%v)", replay, err)
	}
}
