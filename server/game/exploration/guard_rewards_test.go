package exploration

import (
	"bytes"
	"reflect"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestRankedGuardLootSharesOneRollAndKeepsPersonalIDs(t *testing.T) {
	table := make(WorldLootTable)
	for rank := uint32(1); rank <= MaxWorldLevel; rank++ {
		table[rank] = []LootEntry{
			{Item: "material", Probability: DropProbabilityScale, MinQuantity: int64(rank), MaxQuantity: int64(rank) + 2},
			{Item: "keepsake", Probability: DropProbabilityScale, MinQuantity: 1, MaxQuantity: 1, Direct: true},
			{Item: "disabled", Probability: 0, MinQuantity: 1, MaxQuantity: 1},
		}
	}
	layout := Layout{Key: "ranked", WorldLoot: table}
	batch := netcode.RoomEvents{Room: "room", Epoch: 10, Tick: 20, OccurredAt: time.Now(),
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: "owner", State: netcode.MemberConnected},
			{Actor: 2, Principal: "guest", State: netcode.MemberReconnecting},
			{Principal: "reserved", State: netcode.MemberReserved},
		},
		Events: []netcode.WorldEvent{GuardDefeatAt(netcode.WorldEvent{Kind: 4, Target: combat.FirstGuardActor},
			netcode.SpatialPosition{X: 1, Y: 5, Z: 9}, 3, 1, []netcode.ActorID{1}, 8)}}
	first, err := layout.ResolveGuardRewards(batch, 4)
	retry, again := layout.ResolveGuardRewards(batch, 4)
	if err != nil || again != nil || !reflect.DeepEqual(first, retry) || len(first.Drops) != 4 {
		t.Fatalf("defeat did not produce replayable personal awards: %+v (%v, %v)", first, err, again)
	}
	seen := make(map[string]bool)
	for i, drop := range first.Drops {
		if seen[drop.ID] || drop.Space != 3 || drop.Height != 5 {
			t.Fatalf("expected a unique personal award at the defeat position: %+v", drop)
		}
		if other := first.Drops[i%2]; drop.Reward != other.Reward || drop.Direct != other.Direct {
			t.Fatalf("the kill rolled different item lists: %+v", first.Drops)
		}
		seen[drop.ID] = true
	}
	if first.Drops[0].Reward.Quantity < 8 || first.Drops[0].Reward.Quantity > 10 || !first.Drops[1].Direct {
		t.Fatalf("world level eight or direct delivery was ignored: %+v", first.Drops)
	}
}

func TestGuardDefeatSeparatesPublicPositionAndPrivateEligibility(t *testing.T) {
	point := Point{X: 5, Z: -2}
	event := GuardDefeatEvent(netcode.WorldEvent{Kind: 4, Source: 3, Target: 99}, point, 3, []netcode.ActorID{1, 3}, 1)
	if !bytes.Equal(event.Payload, []byte{5, 0, 0, 0, 254, 255, 255, 255}) {
		t.Fatalf("unexpected public defeat data %x", event.Payload)
	}
	batch := netcode.RoomEvents{Room: "forest", Epoch: 1, Tick: 8, OccurredAt: time.Unix(1, 0), Events: []netcode.WorldEvent{event},
		Members: []netcode.RoomMember{{Actor: 1, Principal: "ally"}, {Actor: 2, Principal: "observer"}, {Actor: 3, Principal: "attacker"},
			{Principal: "waiting", State: netcode.MemberReserved}}}
	rule := Drop{Item: "mark", Quantity: 1}
	layout := Layout{Key: "forest", Drop: &rule}
	rewards, err := layout.ResolveGuardRewards(batch, 4)
	if err != nil || len(rewards.Drops) != 3 || len(rewards.Defeats) != 1 || len(rewards.Defeats[0].Contributors) != 2 {
		t.Fatalf("room rewards disagreed with its seats or combat credit: %+v, %v", rewards, err)
	}
	for i, owner := range []string{"ally", "observer", "attacker"} {
		if got := rewards.Drops[i]; got.Character != owner || got.Position != point || got.Reward != rule {
			t.Fatalf("unexpected personal drop: %+v", got)
		}
	}
	layout.DropAudience = DropForFinisher
	rewards, err = layout.ResolveGuardRewards(batch, 4)
	if err != nil || len(rewards.Drops) != 1 || rewards.Drops[0].Character != "attacker" || len(rewards.Defeats[0].Contributors) != 2 {
		t.Fatalf("unexpected individual reward or credit: %+v, %v", rewards, err)
	}
	layout.CriticalEncounters = []CriticalEncounter{{Key: "warden", Guard: 1}}
	batch.Events[0].Target = combat.FirstGuardActor
	rewards, err = layout.ResolveGuardRewards(batch, 4)
	if err != nil || len(rewards.Drops) != 1 || !rewards.Drops[0].Direct {
		t.Fatalf("a critical guard produced ground loot: %+v, %v", rewards, err)
	}
	batch.Events[0].ServerData = nil
	if _, err := layout.ResolveGuardRewards(batch, 4); err == nil {
		t.Fatal("public coordinates were accepted as sufficient evidence to grant rewards")
	}
}

func TestWorldBossOffersExchangeAcrossMapsWithoutGroundLoot(t *testing.T) {
	item := Drop{Item: "ore", Quantity: 1}
	layout := Layout{Key: "forest", Drop: &item, BossRewards: []BossRewardRule{{Guard: 1, Radius: 800, Items: []Drop{item}}}}
	batch := netcode.RoomEvents{Room: "forest-room", Epoch: 1, Tick: 5, OccurredAt: time.Unix(1, 0),
		Members: []netcode.RoomMember{
			{Actor: 1, Principal: "fighter", State: netcode.MemberConnected},
			{Actor: 2, Principal: "visitor", State: netcode.MemberConnected},
			{Actor: 3, Principal: "reserved", State: netcode.MemberReserved},
		},
		Events: []netcode.WorldEvent{GuardDefeatEvent(netcode.WorldEvent{Kind: 4, Target: combat.FirstGuardActor}, Point{}, 1, []netcode.ActorID{1}, 1)},
	}
	rewards, err := layout.ResolveWorldGuardRewards(batch, 4, []string{"other-map", "visitor"})
	if err != nil || len(rewards.Drops) != 0 || len(rewards.Bosses) != 1 ||
		!reflect.DeepEqual(rewards.Bosses[0].Characters, []string{"fighter", "other-map", "visitor"}) {
		t.Fatalf("boss reward differed from the world roster or created loot: %+v (%v)", rewards, err)
	}
}
