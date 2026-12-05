//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"errors"
	"math"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

type spatialStrike struct {
	Owner, Source netcode.ActorID
	Action        uint32
	Sequence      uint64
	Started       netcode.Tick
	Anchor        spatial.Point
	Space         uint32
	Direction     byte
	Damage, Range int32
	Element       combat.AttackElement
	Hit           map[uint32]bool `json:",omitempty"`
	Notices       uint32
}

func (w *spatialExpedition) attack(command netcode.Command, seat *spatialSeat, attack spatial.Attack, tier int, events *[]netcode.WorldEvent) {
	fighter, profile := seat.fighter(), seat.profile()
	base := (combat.FighterAttributes{}).Effective()
	stats := profile.Attributes.Effective()
	damage := int32(min(1_000_000, (int64(attack.Damage)*int64(*stats.Damage)+int64(*base.Damage)/2)/int64(*base.Damage)+
		int64(profile.ActionDamageBonus(command.Kind))+int64(combat.EffectiveModifiers(fighter.Buffs, w.state.Tick, w.wallTimeMS).Attack)))
	wait, damage := chargedTiming(attack.Hold, tier, attack.CooldownMS, damage)
	fighter.setReady(command.Kind, w.state.Tick+w.residencyTicks(wait))
	strike := spatialStrike{Owner: command.Actor, Source: fighter.Actor, Action: command.Kind, Sequence: command.Sequence,
		Started: w.state.Tick, Anchor: seat.Position, Space: seat.Space, Direction: command.Payload[0],
		Damage: damage, Range: *stats.Range, Element: profile.Element}
	if !w.resolveSpatialStrike(&strike, seat, attack, events) {
		w.state.Strikes = append(w.state.Strikes, strike)
	}
}

func (w *spatialExpedition) advanceSpatialStrikes(events *[]netcode.WorldEvent, fighting bool) {
	pending := w.state.Strikes[:0]
	for _, strike := range w.state.Strikes {
		seat := w.state.Seats[strike.Owner]
		if fighting && seat != nil && seat.Space == strike.Space &&
			!w.resolveSpatialStrike(&strike, seat, w.attacks[strike.Action], events) {
			pending = append(pending, strike)
		}
	}
	clear(w.state.Strikes[len(pending):])
	w.state.Strikes = pending
}

func (w *spatialExpedition) resolveSpatialStrike(strike *spatialStrike, seat *spatialSeat, attack spatial.Attack, events *[]netcode.WorldEvent) bool {
	origin := attack.WorldOrigin(strike.Anchor, strike.Direction, w.mapDef.Body)
	event := netcode.WorldEvent{Kind: 3, Source: strike.Source,
		Recipients: &netcode.EventRecipients{Only: []netcode.ActorID{strike.Owner}}}
	var additional [spatialHitsPerNotice - 1]*combat.HitTarget
	count := 0
	first := -1
	publish := func() {
		if event.Kind == ArenaHitEvent {
			event.Payload = combat.EncodeHit(strike.Element, strike.Action, additional[:count]...)
		}
		if strike.Sequence != 0 {
			event.Origin = (netcode.Command{Actor: strike.Owner, Sequence: strike.Sequence}).PredictionOrigin(strike.Notices)
		}
		strike.Notices++
		(*events)[first] = event
		event.Kind, first, count = 3, -1, 0
	}
	trackHits := len(attack.Sweep) != 0 || len(attack.Boxes) > 1
	scan := func(box spatial.Box, delta spatial.Point) {
		bounds := box
		if delta != (spatial.Point{}) {
			bounds = box.Union(box.Translate(delta))
		}
		w.scratch = w.targets.query(bounds, w.scratch)
		slices.Sort(w.scratch)
		for _, target := range w.scratch {
			if _, active := w.active[target]; !active || w.regionSpaces[w.guardRegion[target]] != strike.Space ||
				strike.Hit[target] || w.health(target) == 0 || !w.spatialStrikeReaches(seat, origin, box, delta, w.guardPosition(target)) {
				continue
			}
			if first == -1 {
				// The attack notice precedes any defeat caused by the hit.
				first = len(*events)
				*events = append(*events, netcode.WorldEvent{})
			}
			dealt := w.hitSpatialGuard(target, strike.Owner, strike.Source, strike.Damage, events)
			actor := spatialGuardBase + netcode.ActorID(target)
			if event.Kind != ArenaHitEvent {
				event.Kind, event.Target, event.Value = ArenaHitEvent, actor, dealt
			} else {
				additional[count] = &combat.HitTarget{Actor: uint32(actor), Damage: dealt}
				count++
			}
			if trackHits {
				if strike.Hit == nil {
					strike.Hit = make(map[uint32]bool)
				}
				strike.Hit[target] = true
			}
			if count == len(additional) {
				publish()
			}
		}
	}
	finished := true
	if strike.Damage > 0 && strike.Range > 0 {
		finished = sweepStrikeBoxes(strike, attack, w.state.Tick, w.config.TicksPerSecond, scan)
	}
	if first != -1 {
		publish()
	} else if finished && strike.Notices == 0 {
		first = len(*events)
		*events = append(*events, netcode.WorldEvent{})
		publish()
	}
	return finished
}

// Resolve each authored segment within the elapsed tick, including a bend when
// two consecutive poses fall in the same tick.
func sweepStrikeBoxes(strike *spatialStrike, attack spatial.Attack, tick netcode.Tick, rate uint32, visit func(spatial.Box, spatial.Point)) bool {
	base := *(combat.FighterAttributes{}).Effective().Range
	scale := func(z int32) int32 {
		return int32(max(-int64(spatial.CoordinateLimit), min(int64(spatial.CoordinateLimit), int64(z)*int64(strike.Range)/int64(base))))
	}
	visitBoxes := func(start, end spatial.Point) {
		start.Z, end.Z = scale(start.Z), scale(end.Z)
		for _, shape := range attack.Boxes {
			shape.Min.Z, shape.Max.Z = scale(shape.Min.Z), scale(shape.Max.Z)
			if shape.Min.Z == shape.Max.Z {
				continue
			}
			from := attack.WorldBox(shape.Translate(start), strike.Anchor, strike.Direction)
			to := attack.WorldBox(shape.Translate(end), strike.Anchor, strike.Direction)
			visit(from, to.Min.Sub(from.Min))
		}
	}
	if len(attack.Sweep) == 0 {
		visitBoxes(spatial.Point{}, spatial.Point{})
		return true
	}
	age := int64(tick-strike.Started) * 1000
	previous := max(0, age-1000)
	for i := 1; i < len(attack.Sweep); i++ {
		first, next := attack.Sweep[i-1], attack.Sweep[i]
		start, end := int64(first.AtMS)*int64(rate), int64(next.AtMS)*int64(rate)
		if age < start {
			break
		}
		if previous > end {
			continue
		}
		from, to := max(previous, start)-start, min(age, end)-start
		visitBoxes(strikeOffset(first.Offset, next.Offset, from, end-start), strikeOffset(first.Offset, next.Offset, to, end-start))
	}
	return age >= int64(attack.Sweep[len(attack.Sweep)-1].AtMS)*int64(rate)
}

func strikeOffset(from, to spatial.Point, elapsed, duration int64) spatial.Point {
	coordinate := func(a, b int32) int32 { return a + int32(int64(b-a)*elapsed/duration) }
	return spatial.Point{X: coordinate(from.X, to.X), Y: coordinate(from.Y, to.Y), Z: coordinate(from.Z, to.Z)}
}

func (w *spatialExpedition) spatialStrikeReaches(seat *spatialSeat, origin spatial.Point, box spatial.Box, delta, feet spatial.Point) bool {
	body := w.mapDef.Body
	if delta == (spatial.Point{}) {
		return w.lib.cylinderOverlaps(feet, body, box) && w.strikeReachesCylinder(seat, origin, box, feet)
	}
	entry, exit, hit := box.SweepCylinder(delta, feet, body)
	if !hit {
		return false
	}
	for _, time := range [3]float64{entry, (entry + exit) / 2, exit} {
		part := func(distance int32) int32 { return int32(math.Round(float64(distance) * time)) }
		at := box.Translate(spatial.Point{X: part(delta.X), Y: part(delta.Y), Z: part(delta.Z)})
		if w.strikeReachesCylinder(seat, origin, at, feet) {
			return true
		}
	}
	return false
}

func (w *spatialExpedition) validateSpatialStrikes(state spatialState) error {
	limit := 0
	for _, attack := range w.attacks {
		if len(attack.Sweep) != 0 {
			limit += strikeConcurrency(attack)
		}
	}
	if len(state.Strikes) > limit*SpatialExpeditionBodies(w.config.MaxPlayers, w.layout) {
		return errors.New("too many spatial strikes in checkpoint")
	}
	for _, strike := range state.Strikes {
		attack := w.attacks[strike.Action]
		if len(attack.Sweep) == 0 || state.Seats[strike.Owner] == nil || strike.Source == 0 || strike.Source >= state.NextFighter ||
			strike.Started == 0 || strike.Started > state.Tick ||
			state.Tick-strike.Started >= w.residencyTicks(attack.Sweep[len(attack.Sweep)-1].AtMS) ||
			!w.mapDef.ValidPosition(strike.Anchor) || w.spaceAt(strike.Anchor) != strike.Space || strike.Direction > 3 ||
			strike.Damage <= 0 || strike.Damage > 1_000_000 || strike.Range <= 0 || strike.Range > 1_000_000 ||
			!strike.Element.Valid() || strike.Notices > uint32(len(strike.Hit)) || (strike.Notices == 0) != (len(strike.Hit) == 0) {
			return errors.New("invalid spatial strike checkpoint")
		}
		for guard, hit := range strike.Hit {
			if !hit || int(guard) >= len(w.guards) {
				return errors.New("invalid spatial strike hit in checkpoint")
			}
		}
	}
	return nil
}

func strikeConcurrency(attack spatial.Attack) int {
	if len(attack.Sweep) == 0 {
		return 1
	}
	cooldown := attack.CooldownMS
	if attack.Hold != nil {
		for _, tier := range attack.Hold.Tiers {
			cooldown = min(cooldown, tier.CooldownMS)
		}
	}
	duration := attack.Sweep[len(attack.Sweep)-1].AtMS
	return 1 + int((duration+cooldown-1)/cooldown)
}
