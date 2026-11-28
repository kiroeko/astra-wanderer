package exploration

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestPortalTraversalRequiresSubscriptionAndInteractionRadius(t *testing.T) {
	portal := Portal{Key: "gate", Position: Point{X: -1001, Z: -1}, Radius: 20}
	for _, tc := range []struct {
		name    string
		radius  uint32
		x, z    int32
		space   uint32
		allowed bool
	}{
		{"same negative cell", 0, -1002, -1, 0, true},
		{"across negative x boundary", 0, -1000, -1, 0, false},
		{"across zero z boundary", 0, -1001, 0, 0, false},
		{"neighbor cells subscribed", 1, -1000, 0, 0, true},
		{"subscribed but too far", 1, -970, -1, 0, false},
		{"same coordinates on another floor", 1, -1001, -1, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layout := &Layout{Portals: []Portal{portal}, RecordGrid: &netcode.RecordGrid{CellSize: 1000, Radius: tc.radius}}
			actor := combat.WithView(netcode.ActorState{Space: tc.space, X: tc.x, Z: tc.z}, &combat.View{Health: 1})
			got := layout.CanEnter(portal, actor)
			if got != tc.allowed {
				t.Fatalf("expected reachable=%t, got %t", tc.allowed, got)
			}
		})
	}
}
