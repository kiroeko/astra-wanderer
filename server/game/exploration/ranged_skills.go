package exploration

import (
	"fmt"
	"maps"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	OrdinaryArrowAction = 8
	ChargedArrowAction  = 9
	BurstAction         = 10
)

// RangedSkill describes one projectile skill in map units and milliseconds.
type RangedSkill struct {
	Key           string              `json:"key"`
	RequiresGrant bool                `json:"requires_grant,omitempty"`
	Speed         int32               `json:"speed"`
	LifetimeMS    uint32              `json:"lifetime_ms"`
	HeldFlightMS  uint32              `json:"held_flight_ms,omitempty"`
	CooldownMS    uint32              `json:"cooldown_ms"`
	Hold          *combat.ChargeRules `json:"hold,omitempty"`
	Damage        int32               `json:"damage"`
}

// RangedSkills maps the room action ID to the trajectory emitted by that skill.
type RangedSkills map[uint32]RangedSkill

func (s RangedSkills) Allows(action uint32, grants []uint32) bool {
	skill, found := s[action]
	return found && (!skill.RequiresGrant || slices.Contains(grants, action))
}

// ValidateFighterActions bounds the combination of shared map actions and
// template grants used to reserve the room's projectile space.
func (s RangedSkills) ValidateFighterActions(grants []uint32) error {
	available := 0
	for action := range s {
		if s.Allows(action, grants) {
			available++
		}
	}
	if available > combat.MaxFighterProjectileActions {
		return fmt.Errorf("a fighter has %d ranged actions on this map, maximum %d", available, combat.MaxFighterProjectileActions)
	}
	return nil
}

func (m Layout) ProjectileSkills() RangedSkills {
	if m.RangedSkills != nil || m.Spatial != nil || m.Home {
		return m.RangedSkills
	}
	return DefaultRangedSkills()
}

func (m Layout) CheckSpatialProjectileCapacity(seats int) error {
	skills := m.RangedSkills
	if err := skills.validate(); err != nil {
		return err
	}
	for _, attack := range m.Spatial.Attacks {
		if skills[attack.Kind].Key != "" {
			return fmt.Errorf("spatial attack %q reuses ranged action %d", attack.Name, attack.Kind)
		}
	}
	fighters := seats
	if m.UsesSpatialFormation() {
		fighters *= combat.FormationSize
	}
	flights := skills.ProjectileCapacity(fighters)
	grid := m.InterestGrid()
	portals, err := m.PortalRecords()
	if err != nil {
		return err
	}
	base := netcode.MeasureRegionUpdate(portals)
	cost := netcode.MeasureRegionUpdate([]netcode.RegionChange{{Record: netcode.RoomRecord{
		Collection: spatial.ProjectileCollection, ID: "18446744073709551615", Data: make([]byte, spatial.ProjectileRecordBytes)}}})
	if base.Records+m.spatialObjects.cost.Records+flights > grid.RecordLimit() ||
		base.Bytes+m.spatialObjects.cost.Bytes+int64(flights)*cost.Bytes > grid.ByteLimit() ||
		skills.ProjectileChanges(fighters) > netcode.MaxRegionChangesPerTick-WorldObjectRecordsPerTick {
		return fmt.Errorf("spatial ranged skills cannot fit regional records for %d fighters", fighters)
	}
	return nil
}

func DefaultRangedSkills() RangedSkills {
	return RangedSkills{
		OrdinaryArrowAction: {Key: "ordinary-bow", Speed: 24_000, LifetimeMS: 500, CooldownMS: 1_000, Damage: 24},
		ChargedArrowAction: {Key: "charged-bow", RequiresGrant: true, Speed: 24_000, LifetimeMS: 500, HeldFlightMS: 6_000, CooldownMS: 8_000, Damage: 55,
			Hold: &combat.ChargeRules{MovePercent: 65, Tiers: []combat.ChargeTier{{HoldMS: 1_000, CooldownMS: 8_000, PowerPercent: 150}}}},
		BurstAction: {Key: "burst", RequiresGrant: true, Speed: 24_000, LifetimeMS: 500, CooldownMS: 12_000, Damage: 65},
	}
}

func (s RangedSkills) validate() error {
	if len(s) > combat.MaxProjectileActions {
		return fmt.Errorf("ranged_skills allows up to %d actions per map", combat.MaxProjectileActions)
	}
	keys := make(map[string]bool, len(s))
	for _, action := range slices.Sorted(maps.Keys(s)) {
		skill := s[action]
		if action < combat.MinProjectileAction || !validKey(skill.Key) || keys[skill.Key] {
			return fmt.Errorf("ranged skill %d has a reserved action ID or invalid/duplicate key %q", action, skill.Key)
		}
		if err := skill.validate(); err != nil {
			return fmt.Errorf("ranged skill %d (%s): %w", action, skill.Key, err)
		}
		keys[skill.Key] = true
	}
	return s.ValidateFighterActions(nil)
}

func (s RangedSkill) validate() error {
	if s.Speed < 480 || s.Speed > 240_000 || s.Damage < 1 || s.Damage > 1_000_000 ||
		s.LifetimeMS < 1 || s.LifetimeMS > 60_000 || s.CooldownMS < 1 || s.CooldownMS > 600_000 ||
		s.HeldFlightMS > 60_000 || s.Hold == nil && s.HeldFlightMS != 0 {
		return fmt.Errorf("speed, lifetime, cooldown or damage is outside the supported range")
	}
	return s.Hold.Validate()
}

// ProjectileCapacity reserves all flights that legal commands can leave in the
// air. Rounding both durations up to whole ticks cannot increase this bound.
func (s RangedSkills) ProjectileCapacity(seats int) int {
	largest, other := 0, 0
	for _, skill := range s {
		switch flights := skill.MaxLiveFlights(); {
		case flights >= largest:
			largest, other = flights, largest
		case flights > other:
			other = flights
		}
	}
	return seats * (largest + other)
}

func (s RangedSkill) MaxLiveFlights() int {
	wait := s.CooldownMS
	if s.Hold != nil {
		for _, tier := range s.Hold.Tiers {
			wait = min(wait, tier.CooldownMS)
		}
	}
	return ceilQuotient(int(max(s.LifetimeMS, s.HeldFlightMS)), int(wait))
}

func (s RangedSkills) ProjectileChanges(seats int) int {
	return s.ProjectileCapacity(seats) + min(len(s), combat.MaxFighterProjectileActions)*seats
}

// CheckProjectileCapacity runs when the layout is built and again when the
// effective seat count is known. A viable room never rejects a shot for load.
func (c *CollisionCatalog) CheckProjectileCapacity(skills RangedSkills, seats int) error {
	if seats < 1 || seats > netcode.MaxRoomPlayers*combat.FormationSize {
		return fmt.Errorf("invalid seat count %d for projectile projection", seats)
	}
	if err := skills.validate(); err != nil {
		return err
	}
	flights := skills.ProjectileCapacity(seats)
	if edits := skills.ProjectileChanges(seats); edits > netcode.MaxRegionChangesPerTick-WorldObjectRecordsPerTick {
		return fmt.Errorf("ranged skills at %d seats require %d regional changes per tick; adjust seat count or skill timings", seats, edits)
	}
	record := netcode.RegionChange{Record: netcode.RoomRecord{Collection: projectile.Collection,
		ID: "18446744073709551615", Data: make([]byte, projectile.RecordBytes)}}
	bytes := c.regionFootprint.Bytes + int64(flights)*netcode.MeasureRegionUpdate([]netcode.RegionChange{record}).Bytes
	if c.regionFootprint.Records+flights > c.grid.RecordLimit() || bytes > c.grid.ByteLimit() {
		return fmt.Errorf("regional graph and portal footprint plus %d live projectiles exceed the regional record budget (%d records, %d bytes needed)",
			flights, c.regionFootprint.Records+flights, bytes)
	}
	return nil
}

func (s RangedSkill) LifetimeTicks(rate uint32, held bool) netcode.Tick {
	if held && s.HeldFlightMS != 0 {
		return skillTicks(s.HeldFlightMS, rate)
	}
	return skillTicks(s.LifetimeMS, rate)
}

func (s RangedSkill) HasLifetime(ticks netcode.Tick, rate uint32) bool {
	return ticks == s.LifetimeTicks(rate, false) || ticks == s.LifetimeTicks(rate, true)
}
func (s RangedSkill) CooldownTicks(rate uint32) netcode.Tick { return skillTicks(s.CooldownMS, rate) }

func skillTicks(ms, rate uint32) netcode.Tick { return netcode.Tick(ceilQuotient(int(ms*rate), 1_000)) }

func ceilQuotient(value, divisor int) int { return (value + divisor - 1) / divisor }
