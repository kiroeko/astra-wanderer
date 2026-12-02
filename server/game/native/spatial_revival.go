//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) recoverSpatialBeacons(players []netcode.PlayerInput, frame *netcode.Frame) {
	if !w.layout.SpatialCampaign || w.state.Dungeon != nil || len(w.layout.RevivalPoints) == 0 {
		return
	}
	for _, player := range players {
		seat := w.state.Seats[player.Actor]
		if seat == nil {
			continue
		}
		beacon, close := w.layout.RevivalAtSpatial(seat.Position, seat.Space, w.worldObjects.active)
		if !player.Observing || !close {
			seat.Recovery = nil
			continue
		}
		if seat.Recovery == nil || seat.Recovery.Point != beacon.Key {
			seat.Recovery = &formationBeacon{Point: beacon.Key, NextPulse: w.state.Tick + netcode.Tick(w.config.TicksPerSecond)}
		}
		if seat.fighter().Health > 0 && seat.BeaconPrincipal != "" && !seat.Recovery.Observed {
			payload, _ := json.Marshal(combat.BeaconVisit{Principal: seat.BeaconPrincipal, Point: beacon.Key})
			frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.BeaconEnteredEvent, Source: seat.fighter().Actor,
				ServerData: payload, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
			seat.Recovery.Observed = true
		}
		if w.state.Tick < seat.Recovery.NextPulse {
			continue
		}
		seat.Recovery.NextPulse = w.state.Tick + netcode.Tick(w.config.TicksPerSecond)
		for i := range seat.Formation.Bodies {
			body := &seat.Formation.Bodies[i]
			if body.WithdrawUntil != 0 && !beacon.SpatialPoint().Near(body.LastPosition, beacon.Radius) {
				continue
			}
			body.Health = min(body.MaxHealth, body.Health+beacon.RecoveryAmount(body.MaxHealth, w.state.WorldRank.Level))
		}
	}
}
