package exploration

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const ProjectileCollection = "expedition-projectiles"
const ProjectileRecordBytes = 44

// RangedSkill describes one projectile skill in map units and milliseconds.
type RangedSkill struct {
	Speed      int32  `json:"speed"`
	LifetimeMS uint32 `json:"lifetime_ms"`
	CooldownMS uint32 `json:"cooldown_ms"`
	ChargeMS   uint32 `json:"charge_ms"`
	Damage     int32  `json:"damage"`
}

type RangedSkills struct {
	Ordinary RangedSkill `json:"ordinary"`
	Charged  RangedSkill `json:"charged"`
}

func (m Layout) ProjectileSkills() RangedSkills {
	if m.RangedSkills != nil {
		return *m.RangedSkills
	}
	return RangedSkills{
		Ordinary: RangedSkill{Speed: 24_000, LifetimeMS: 500, CooldownMS: 1_000, Damage: 24},
		Charged:  RangedSkill{Speed: 24_000, LifetimeMS: 6_000, CooldownMS: 8_000, ChargeMS: 1_000, Damage: 55},
	}
}

func (s RangedSkills) validate() error {
	if err := s.Ordinary.validate(); err != nil {
		return fmt.Errorf("ordinary ranged skill: %w", err)
	}
	if err := s.Charged.validate(); err != nil {
		return fmt.Errorf("charged ranged skill: %w", err)
	}
	if s.Ordinary.ChargeMS != 0 || s.Charged.ChargeMS == 0 {
		return fmt.Errorf("ordinary ranged skill must launch immediately and charged skill must have a windup")
	}
	return nil
}

func (s RangedSkill) validate() error {
	if s.Speed < 480 || s.Speed > 240_000 || s.Damage < 1 || s.Damage > 1_000_000 ||
		s.LifetimeMS < 1 || s.LifetimeMS > 60_000 || s.CooldownMS < 1 || s.CooldownMS > 600_000 || s.ChargeMS > 60_000 {
		return fmt.Errorf("speed, lifetime, cooldown, windup or damage is outside the supported range")
	}
	return nil
}

// ProjectileCapacity reserves all flights that legal commands can leave in the
// air. Rounding both durations up to whole ticks cannot increase this bound.
func (s RangedSkills) ProjectileCapacity(seats int) int {
	return seats * (s.Ordinary.MaxLiveFlights() + s.Charged.MaxLiveFlights())
}

func (s RangedSkill) MaxLiveFlights() int {
	return ceilQuotient(int(s.LifetimeMS), int(s.CooldownMS+s.ChargeMS))
}

func (s RangedSkills) ProjectileChanges(seats int) int {
	return s.ProjectileCapacity(seats) + 2*seats // Existing flights plus each seat's two possible launches.
}

// CheckProjectileCapacity runs when the layout is built and again when the
// effective seat count is known. A viable room never rejects a shot for load.
func (c *CollisionCatalog) CheckProjectileCapacity(skills RangedSkills, seats int) error {
	if seats < 1 || seats > netcode.MaxRoomPlayers {
		return fmt.Errorf("invalid seat count %d for projectile projection", seats)
	}
	if err := skills.validate(); err != nil {
		return err
	}
	flights := skills.ProjectileCapacity(seats)
	if edits := skills.ProjectileChanges(seats); edits > netcode.MaxRegionChangesPerTick-WorldObjectRecordsPerTick {
		return fmt.Errorf("ranged skills at %d seats require %d regional changes per tick; adjust seat count or skill timings", seats, edits)
	}
	record := netcode.RegionChange{Record: netcode.RoomRecord{Collection: ProjectileCollection,
		ID: "18446744073709551615", Data: make([]byte, ProjectileRecordBytes)}}
	bytes := c.regionFootprint.Bytes + int64(flights)*netcode.MeasureRegionUpdate([]netcode.RegionChange{record}).Bytes
	if c.regionFootprint.Records+flights > c.grid.RecordLimit() || bytes > c.grid.ByteLimit() {
		return fmt.Errorf("regional graph and portal footprint plus %d live projectiles exceed the regional record budget (%d records, %d bytes needed)",
			flights, c.regionFootprint.Records+flights, bytes)
	}
	return nil
}

func (s RangedSkill) LifetimeTicks(rate uint32) netcode.Tick { return skillTicks(s.LifetimeMS, rate) }
func (s RangedSkill) CooldownTicks(rate uint32) netcode.Tick { return skillTicks(s.CooldownMS, rate) }
func (s RangedSkill) ChargeTicks(rate uint32) netcode.Tick   { return skillTicks(s.ChargeMS, rate) }

func skillTicks(ms, rate uint32) netcode.Tick { return netcode.Tick(ceilQuotient(int(ms*rate), 1_000)) }

func ceilQuotient(value, divisor int) int { return (value + divisor - 1) / divisor }
