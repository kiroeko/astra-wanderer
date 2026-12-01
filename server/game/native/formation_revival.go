//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type nativeSafeZone struct {
	center exploration.Point
	radius int32
}

type formationBeacon struct {
	Point     string
	NextPulse netcode.Tick
	Observed  bool `json:",omitempty"`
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
		if !player.Observing || active < 0 || !w.campaign[active] {
			form.Recovery = nil
			continue
		}
		state := w.fighters[active]
		beacon, close := w.layout.RevivalAt(exploration.Point{X: state.x, Z: state.z})
		if !close {
			form.Recovery = nil
			continue
		}
		if form.Recovery == nil || form.Recovery.Point != beacon.Key {
			form.Recovery = &formationBeacon{Point: beacon.Key, NextPulse: w.tick + netcode.Tick(w.rate)}
		}
		if state.health > 0 && !form.Recovery.Observed && form.BeaconPrincipal != "" {
			payload, _ := json.Marshal(combat.BeaconVisit{Principal: form.BeaconPrincipal, Point: beacon.Key})
			frame.Events = append(frame.Events, netcode.WorldEvent{Kind: combat.BeaconEnteredEvent, Source: form.Fighters[form.Active].Actor,
				ServerData: payload, Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{}}})
			form.Recovery.Observed = true
		}
		if w.tick < form.Recovery.NextPulse {
			continue
		}
		form.Recovery.NextPulse = w.tick + netcode.Tick(w.rate)
		for _, id := range form.Slots {
			body := form.Fighters[id]
			if body.Actor == 0 {
				w.recoverParkedFighter(beacon, &body.Profile)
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
			health := w.lib.recoverExpeditionPlayer(w.handle, index, beacon.RecoveryAmount(fighter.maxHealth, w.worldRank.Level))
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
	if len(recovered) == 0 {
		return nil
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

func (w *formationExpedition) recoverParkedFighter(beacon exploration.RevivalPoint, profile *combat.PlayerProfile) {
	if profile.Health == nil {
		return
	}
	maximum := *profile.Attributes.Effective().MaxHealth
	if *profile.Health == maximum {
		return
	}
	health := min(maximum, *profile.Health+beacon.RecoveryAmount(maximum, w.worldRank.Level))
	profile.Health = &health
	if profile.Passage != nil {
		// Preserve cooldowns captured when the character put away its weapon.
		passage := *profile.Passage
		passage.Health = health
		profile.Passage = &passage
	}
}
