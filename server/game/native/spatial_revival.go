//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (w *spatialExpedition) advanceSpatialRevivalClocks(input netcode.TickInput) {
	if !w.layout.SpatialCampaign || w.layout.Home || w.layout.Dungeon != nil && !w.layout.Dungeon.Quest || w.state.Dungeon.frozen() {
		return
	}
	for _, player := range input.Players {
		if seat := w.state.Seats[player.Actor]; seat != nil && seat.Formation != nil {
			hazard := ""
			if w.layout.Dungeon == nil && seat.fighter().Health > 0 {
				hazard = w.layout.AccidentAt(seat.Position)
			}
			seat.Revival.advance(input.Tick, w.config.TicksPerSecond, player, seat.alive(), hazard)
		}
	}
}

func (w *spatialExpedition) applySpatialBeaconUnlocks(state *netcode.WorldStateInput) error {
	if state == nil || len(w.layout.RevivalPoints) == 0 {
		return nil
	}
	unlocks, err := exploration.ReadRevivalUnlocks(state.Data)
	if err == nil {
		w.state.BeaconUnlocks = unlocks[w.layout.Key]
	}
	return err
}

func (w *spatialExpedition) recoverSpatialBeacons(players []netcode.PlayerInput, frame *netcode.Frame) {
	if len(w.layout.RevivalPoints) == 0 {
		return
	}
	for _, player := range players {
		seat := w.state.Seats[player.Actor]
		if seat == nil || seat.Formation == nil {
			continue
		}
		if !player.Observing || !seat.alive() {
			seat.LastBeacon = ""
			continue
		}
		beacon, protected := w.layout.RevivalAtSpatial(seat.Position, seat.Space, w.worldObjects.active, w.state.BeaconUnlocks)
		if seat.fighter().Health > 0 {
			enterBeacon(seat.fighter().Actor, seat.CampaignPrincipal, beacon.Key, &seat.LastBeacon, frame)
		}
		for i := range seat.Formation.Bodies {
			body := &seat.Formation.Bodies[i]
			if seat.Formation.EffectHold.Holds(body.ID, w.state.Tick) {
				continue
			}
			if combat.BeaconProtection(protected, body.WithdrawUntil != 0, func() bool {
				_, heal := w.layout.RevivalAtSpatial(body.LastPosition, body.LastSpace, w.worldObjects.active, w.state.BeaconUnlocks)
				return heal
			}) {
				body.Health = body.MaxHealth
			}
		}
	}
}
