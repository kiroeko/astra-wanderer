package backend

import (
	"testing"

	"github.com/kiroeko/astra-wanderer/server/gameplay/exploration"
	"github.com/kiroeko/astra-wanderer/server/netcode"
)

func TestPortalTraversalRequiresSubscriptionAndInteractionRadius(t *testing.T) {
	portal := exploration.Portal{Key: "gate", Position: exploration.Point{X: -1001, Z: -1}, Radius: 20}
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
			layout := &exploration.Layout{Portals: []exploration.Portal{portal}, RecordGrid: &netcode.RecordGrid{CellSize: 1000, Radius: tc.radius}}
			got, err := reachablePortal(layout, portal.Key, netcode.ActorState{Space: tc.space, X: tc.x, Z: tc.z, Health: 1})
			if tc.allowed {
				if err != nil || got != portal {
					t.Fatalf("expected reachable portal, got %+v, %v", got, err)
				}
			} else if err != errInteractionOutOfRange {
				t.Fatalf("expected out of range, got %v", err)
			}
		})
	}
}
