//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type nativeSafeZone struct {
	center exploration.Point
	radius int32
}

const wipeRevivalSeconds = 10

type revivalClock struct {
	Due       netcode.Tick
	Link      uint64
	Observed  bool
	Connected bool
	Accident  string
}

func (r *revivalClock) advance(tick netcode.Tick, rate uint32, player netcode.PlayerInput, alive bool, hazard string) {
	if hazard != "" && r.Accident == "" {
		r.Accident, r.Due = hazard, tick
	}
	if r.Accident != "" {
		return
	}
	if alive {
		r.Due = 0
	} else if player.Observing && r.Observed && (!r.Connected || r.Link != player.Link) {
		r.Due = tick
	} else if r.Due == 0 {
		r.Due = tick + wipeRevivalSeconds*netcode.Tick(rate)
	}
	r.Observed = r.Observed || player.Observing
	r.Connected, r.Link = player.Observing, player.Link
}

func (r revivalClock) ready(tick netcode.Tick) bool { return r.Due != 0 && tick >= r.Due }

func (w *formationExpedition) advanceRevivalClocks(input netcode.TickInput) {
	if w.layout.Home || w.layout.Dungeon != nil && !w.layout.Dungeon.Quest || w.dungeon.frozen() {
		return
	}
	for _, player := range input.Players {
		form := w.forms[player.Actor]
		if form == nil {
			continue
		}
		seat := slices.Index(w.players, form.Fighters[form.Active].Actor)
		if seat >= 0 && w.campaign[seat] {
			var hazard string
			if w.layout.Dungeon == nil && w.fighters[seat].health > 0 {
				hazard = w.layout.AccidentAt(spatial.Point{X: w.fighters[seat].x, Z: w.fighters[seat].z})
			}
			form.Revival.advance(input.Tick, w.rate, player, w.livingFormation(form), hazard)
		}
	}
}

func (e *expedition) configureSafeZones(unlocks map[string]time.Time) error {
	zones := make([]nativeSafeZone, 0, len(e.layout.RevivalPoints)+len(e.layout.MonsterExclusionZones))
	for _, zone := range e.layout.MonsterExclusionZones {
		zones = append(zones, nativeSafeZone{center: zone.Position, radius: zone.Radius})
	}
	for _, point := range e.layout.RevivalPoints {
		if point.Unlocked(unlocks) {
			zones = append(zones, nativeSafeZone{center: point.Position, radius: point.Radius})
		}
	}
	if (len(zones) != 0 || len(e.beaconUnlocks) != 0) && e.lib.setExpeditionSafeZones(e.handle, zones) != 0 {
		return errors.New("cannot configure expedition monster protection")
	}
	e.beaconUnlocks = unlocks
	return nil
}

func (e *expedition) applyBeaconUnlocks(state *netcode.WorldStateInput) error {
	if state == nil || len(e.layout.RevivalPoints) == 0 {
		return nil
	}
	unlocks, err := exploration.ReadRevivalUnlocks(state.Data)
	if err != nil {
		return err
	}
	if current := unlocks[e.layout.Key]; !maps.Equal(e.beaconUnlocks, current) {
		return e.configureSafeZones(current)
	}
	return nil
}

func validBeaconImage(layout *exploration.Layout, unlocks map[string]time.Time) bool {
	for key, at := range unlocks {
		if _, found := layout.Revival(key); !found || at.IsZero() {
			return false
		}
	}
	return true
}

func enterBeacon(actor netcode.ActorID, principal, point string, previous *string, frame *netcode.Frame) {
	if point != "" && point != *previous && principal != "" {
		payload, _ := json.Marshal(combat.BeaconVisit{Principal: principal, Point: point})
		frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.BeaconEnteredEvent, Source: actor,
			ServerData: payload, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
	}
	*previous = point
}

func (w *formationExpedition) recoverAtBeacons(players []netcode.PlayerInput, frame *netcode.Frame) error {
	if len(w.layout.RevivalPoints) == 0 {
		return nil
	}
	var recovered map[netcode.ActorID]int32
	for _, player := range players {
		form := w.forms[player.Actor]
		if form == nil {
			continue
		}
		active := slices.Index(w.players, form.Fighters[form.Active].Actor)
		if !player.Observing || active < 0 || !w.campaign[active] || !w.livingFormation(form) {
			form.LastBeacon = ""
			continue
		}
		state := w.fighters[active]
		beacon, close := w.layout.RevivalAt(exploration.Point{X: state.x, Z: state.z}, w.beaconUnlocks)
		if state.health > 0 {
			enterBeacon(form.Fighters[form.Active].Actor, form.CampaignPrincipal, beacon.Key, &form.LastBeacon, frame)
		}
		for _, id := range form.Slots {
			body := form.Fighters[id]
			if form.EffectHold.Holds(id, w.tick) {
				continue
			}
			if body.Actor == 0 {
				if close {
					recoverParkedFighter(&body.Profile)
				}
				continue
			}
			index := slices.Index(w.players, body.Actor)
			if index < 0 {
				continue
			}
			fighter := &w.fighters[index]
			if fighter.health >= fighter.maxHealth {
				continue
			}
			if !combat.BeaconProtection(close, index != active, func() bool {
				_, protected := w.layout.RevivalAt(exploration.Point{X: fighter.x, Z: fighter.z}, w.beaconUnlocks)
				return protected
			}) {
				continue
			}
			health := w.lib.recoverExpeditionPlayer(w.handle, index, fighter.maxHealth-fighter.health)
			if health < 0 {
				return errors.New("cannot apply beacon recovery to an expedition fighter")
			}
			fighter.health = health
			if recovered == nil {
				recovered = make(map[netcode.ActorID]int32)
			}
			recovered[body.Actor] = health
		}
	}
	for i, actor := range frame.Actors {
		if health, changed := recovered[actor.ID]; changed {
			view := combat.ReadView(actor)
			view.Health = health
			frame.Actors[i] = combat.WithView(actor, view)
		}
	}
	return nil
}

func recoverParkedFighter(profile *combat.PlayerProfile) {
	if profile.Health == nil {
		return
	}
	maximum := *profile.Attributes.Effective().MaxHealth
	if *profile.Health == maximum {
		return
	}
	profile.Health = &maximum
	if profile.Passage != nil {
		passage := *profile.Passage
		passage.Health = maximum
		profile.Passage = &passage
	}
}
