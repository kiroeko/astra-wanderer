//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type pendingRevival struct {
	Due     netcode.Tick
	Percent int32
}

func revivalTicks(ms, rate uint32) netcode.Tick {
	return netcode.Tick((uint64(ms)*uint64(rate) + 999) / 1000)
}

func (w *formationExpedition) fighterForActor(actor netcode.ActorID) *formationFighter {
	if form := w.forms[w.rewardSeats[actor]]; form != nil {
		for _, fighter := range form.Fighters {
			if fighter.Actor == actor {
				return fighter
			}
		}
	}
	return nil
}

func (w *formationExpedition) castAllyRevival(tick netcode.Tick, command netcode.Command, caster *formationFighter) bool {
	skill := caster.Profile.Revival.Ally
	if skill.Range == 0 || caster.NextRevival > tick || len(command.Payload) != 8 {
		return false
	}
	source := slices.Index(w.players, caster.Actor)
	if source < 0 || w.fighters[source].health <= 0 || binary.LittleEndian.Uint32(command.Payload) != w.revisions[source] {
		return false
	}
	target := netcode.ActorID(binary.LittleEndian.Uint32(command.Payload[4:]))
	recipient := w.fighterForActor(target)
	if recipient == nil || recipient.Revival != nil || target == caster.Actor {
		return false
	}
	index := slices.Index(w.players, target)
	if index < 0 || w.fighters[index].health != 0 {
		return false
	}
	from := exploration.Point{X: w.fighters[source].x, Z: w.fighters[source].z}
	to := exploration.Point{X: w.fighters[index].x, Z: w.fighters[index].z}
	dx, dz, reach := int64(from.X)-int64(to.X), int64(from.Z)-int64(to.Z), int64(skill.Range)
	if dx < -reach || dx > reach || dz < -reach || dz > reach || dx*dx+dz*dz > reach*reach ||
		!w.catalog.InteractionSegmentClear(from, to, w.worldObjects.active) {
		return false
	}
	caster.NextRevival = tick + revivalTicks(skill.CooldownMS, w.rate)
	recipient.Revival = &pendingRevival{Due: tick + revivalTicks(skill.DelayMS, w.rate), Percent: skill.HealthPercent}
	return true
}

// Apply already-triggered effects after native damage and before deciding
// whether anybody can continue. Defeat does not cancel an accepted cast.
func (w *formationExpedition) settleRevival(tick netcode.Tick, frame *netcode.Frame) error {
	for _, event := range frame.Events {
		if event.Kind != ArenaDefeatedEvent || event.Target >= ArenaNPC {
			continue
		}
		if fighter := w.fighterForActor(event.Target); fighter != nil && !fighter.SelfRevived && fighter.Revival == nil {
			effect := fighter.Profile.Revival.OnDefeat
			if effect.HealthPercent > 0 {
				fighter.SelfRevived = true
				fighter.Revival = &pendingRevival{Due: tick + revivalTicks(effect.DelayMS, w.rate), Percent: effect.HealthPercent}
			}
		}
	}
	// Frame actors are already in stable combat order. Updating the matching
	// native seat and projected actor together makes the revive visible this tick.
	for i, actor := range frame.Actors {
		if actor.ID >= ArenaNPC {
			continue
		}
		fighter := w.fighterForActor(actor.ID)
		if fighter == nil || fighter.Revival == nil {
			continue
		}
		revival := fighter.Revival
		index := slices.Index(w.players, actor.ID)
		if index < 0 {
			return errors.New("revival fighter missing from expedition")
		}
		vitals := &w.fighters[index]
		if vitals.health > 0 {
			fighter.Revival = nil
			continue
		}
		if tick >= revival.Due {
			amount := max(1, vitals.maxHealth*revival.Percent/100)
			health := w.lib.recoverExpeditionPlayer(w.handle, index, amount)
			if health <= 0 {
				return errors.New("cannot apply expedition revival skill")
			}
			fighter.Revival = nil
			vitals.health = health
			view := combat.ReadView(actor)
			view.Health = health
			frame.Actors[i] = combat.WithView(actor, view)
		}
	}
	return nil
}

func (w *formationExpedition) validRevival(fighter *formationFighter) bool {
	if fighter.NextRevival > w.tick+revivalTicks(combat.MaxRevivalCooldownMS, w.rate) ||
		fighter.NextRevival != 0 && fighter.Profile.Revival.Ally.Range == 0 ||
		fighter.SelfRevived && fighter.Profile.Revival.OnDefeat.HealthPercent == 0 {
		return false
	}
	revive := fighter.Revival
	if revive == nil {
		return true
	}
	index := slices.Index(w.players, fighter.Actor)
	return fighter.Actor != 0 && index >= 0 && w.fighters[index].health == 0 &&
		revive.Due > w.tick && revive.Due <= w.tick+revivalTicks(combat.MaxRevivalDelayMS, w.rate) &&
		revive.Percent > 0 && revive.Percent <= 100
}

func (w *formationExpedition) dungeonRecovery() (hasFighters, alive, revival bool) {
	for index, actor := range w.players {
		if actor != 0 {
			hasFighters = true
			alive = alive || w.fighters[index].health > 0
		}
	}
	if alive {
		return hasFighters, true, false
	}
	for _, form := range w.forms {
		for _, fighter := range form.Fighters {
			if !slices.Contains(form.Slots, fighter.ID) {
				continue
			}
			alive = alive || fighter.Actor == 0 && (fighter.Profile.Health == nil || *fighter.Profile.Health > 0)
			revival = revival || fighter.Revival != nil
		}
	}
	return hasFighters, alive, revival
}
