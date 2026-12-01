package exploration

import (
	"bytes"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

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
	batch.Events[0].ServerData = nil
	if _, err := layout.ResolveGuardRewards(batch, 4); err == nil {
		t.Fatal("public coordinates were accepted as sufficient evidence to grant rewards")
	}
}
