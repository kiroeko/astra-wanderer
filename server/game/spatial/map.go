package spatial

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
)

// Definition describes the room and its separately partitioned terrain and simulation.
type Definition struct {
	Scenes             string               `json:"scenes"`
	Bounds             Box                  `json:"bounds"`
	Camp               Point                `json:"camp"`
	Body               Cylinder             `json:"body"`
	Network            Reach                `json:"network_interest"`
	Terrain            TerrainDefinition    `json:"terrain"`
	Simulation         SimulationDefinition `json:"simulation"`
	Vaults             []Vault              `json:"vaults,omitempty"`
	ProjectileBlockers []Box                `json:"projectile_blockers,omitempty"`
	MeleeBlockers      []Box                `json:"melee_blockers,omitempty"`
	ChargeResistance   bool                 `json:"charge_resistance,omitempty"`
	Attacks            []Attack             `json:"attacks"`
}

type Guard struct {
	Key      string       `json:"key,omitempty"`
	Position Point        `json:"position"`
	Health   int32        `json:"health"`
	Strike   *GuardStrike `json:"strike,omitempty"`
	Aggro    *GuardAggro  `json:"aggro,omitempty"`
}

const (
	AggroProximity = "proximity"
	AggroRetaliate = "retaliate"
)

type GuardAggro struct {
	Mode        string `json:"mode"`
	Radius      int32  `json:"radius"`
	LeashRadius int32  `json:"leash_radius"`
	MoveSpeed   int32  `json:"move_speed,omitempty"` // Simulation units per second.
}

type GuardStrike struct {
	Damage     int32  `json:"damage"`
	Range      int32  `json:"range"`
	CooldownMS uint32 `json:"cooldown_ms"`
}

// A key grants access to one protected volume for the current seat.
type Vault struct {
	Volume Box   `json:"volume"`
	Key    Point `json:"key"`
	Chest  Point `json:"chest"`
}

type Attack struct {
	Kind       uint32              `json:"kind"`
	Name       string              `json:"name"`
	Damage     int32               `json:"damage"`
	CooldownMS uint32              `json:"cooldown_ms"`
	Boxes      []Box               `json:"boxes"` // Local axes, positive Z is forward.
	Sweep      []SweepPose         `json:"sweep,omitempty"`
	Origin     *Point              `json:"origin,omitempty"`
	Hold       *combat.ChargeRules `json:"hold,omitempty"`
}

// SweepPose translates the attack's local boxes at a time after release.
type SweepPose struct {
	AtMS   uint32 `json:"at_ms"`
	Offset Point  `json:"offset"`
}

const maxAttackBoxOffset = 32_000

const InspectVaultAction uint32 = 2

type View struct {
	Scenes        string   `json:"scenes"`
	Bounds        Box      `json:"bounds"`
	Camp          Point    `json:"camp"`
	Body          Cylinder `json:"body"`
	PrimaryAttack uint32   `json:"primary_attack"`
	ChargeActions []uint32 `json:"charge_actions,omitempty"`
	Vaults        []Vault  `json:"vaults,omitempty"`
}

func (d Definition) View() View {
	result := View{Scenes: d.Scenes, Bounds: d.Bounds, Camp: d.Camp, Body: d.Body,
		PrimaryAttack: d.Attacks[0].Kind, Vaults: slices.Clone(d.Vaults)}
	for _, attack := range d.Attacks {
		if attack.Hold != nil {
			result.ChargeActions = append(result.ChargeActions, attack.Kind)
		}
	}
	return result
}

func (d Definition) Revision() string {
	encoded, _ := json.Marshal(d)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func (d Definition) Validate() error {
	if !validSceneName(d.Scenes) || !d.Bounds.Valid() ||
		d.Body.Radius < 100 || d.Body.Radius > 4_000 || d.Body.Height < 2*d.Body.Radius || d.Body.Height > 8_000 ||
		!d.ValidPosition(d.Camp) ||
		!d.Network.valid() || d.Network.Horizontal == 0 ||
		len(d.Vaults) > 32 || len(d.Attacks) == 0 || len(d.Attacks) > combat.MaxSpatialMeleeActions {
		return fmt.Errorf("invalid spatial map bounds, body, interest or content counts")
	}
	if err := d.Terrain.validate(d.Bounds); err != nil {
		return fmt.Errorf("terrain: %w", err)
	}
	if err := d.Simulation.validate(d.Bounds, d.Body); err != nil {
		return fmt.Errorf("simulation: %w", err)
	}
	for i, vault := range d.Vaults {
		if !vault.Volume.Valid() || !d.Bounds.ContainsBox(vault.Volume) ||
			!d.Bounds.Contains(vault.Key) || vault.Volume.Intersects(d.Body.Bounds(vault.Key)) ||
			vault.Volume.Intersects(d.Body.Bounds(d.Camp)) || !vault.Volume.Contains(vault.Chest) {
			return fmt.Errorf("invalid protected volume, key or chest for vault %d", i)
		}
	}
	for _, blockers := range [][]Box{d.ProjectileBlockers, d.MeleeBlockers} {
		if len(blockers) > 32_768 {
			return fmt.Errorf("too many spatial attack blockers")
		}
		for _, box := range blockers {
			if !box.Valid() || !d.Bounds.ContainsBox(box) {
				return fmt.Errorf("invalid spatial attack blocker")
			}
		}
	}
	attacks := map[uint32]bool{InspectVaultAction: true, combat.SwitchFighterAction: true}
	for _, attack := range d.Attacks {
		if attack.Kind == 0 || attacks[attack.Kind] || !keys.Valid(attack.Name, 64) ||
			attack.Damage < 1 || attack.Damage > 1_000_000 || attack.CooldownMS < 50 || attack.CooldownMS > 60_000 ||
			len(attack.Boxes) == 0 || len(attack.Boxes) > 8 {
			return fmt.Errorf("invalid spatial attack %q", attack.Name)
		}
		attacks[attack.Kind] = true
		if err := attack.Hold.Validate(); err != nil {
			return fmt.Errorf("spatial attack %q: %w", attack.Name, err)
		}
		if p := attack.Origin; p != nil && (p.X < -d.Body.Radius || p.X > d.Body.Radius || p.Y < 0 || p.Y > d.Body.Height ||
			p.Z < -d.Body.Radius || p.Z > d.Body.Radius) {
			return fmt.Errorf("invalid strike origin for spatial attack %q", attack.Name)
		}
		for _, box := range attack.Boxes {
			if !validLocalAttackBox(box) {
				return fmt.Errorf("invalid hitbox for spatial attack %q", attack.Name)
			}
		}
		if err := attack.validateSweep(); err != nil {
			return err
		}
	}
	return nil
}

func validLocalAttackBox(box Box) bool {
	return box.Valid() && box.Min.X >= -maxAttackBoxOffset && box.Min.Y >= -maxAttackBoxOffset && box.Min.Z >= -maxAttackBoxOffset &&
		box.Max.X <= maxAttackBoxOffset && box.Max.Y <= maxAttackBoxOffset && box.Max.Z <= maxAttackBoxOffset
}

func (a Attack) validateSweep() error {
	if len(a.Sweep) == 0 {
		return nil
	}
	if len(a.Sweep) < 2 || len(a.Sweep) > 64 {
		return fmt.Errorf("spatial attack %q requires 2 to 64 sweep poses", a.Name)
	}
	for i, pose := range a.Sweep {
		if pose.AtMS > 60_000 || i > 0 && pose.AtMS <= a.Sweep[i-1].AtMS ||
			pose.Offset.X < -2*maxAttackBoxOffset || pose.Offset.X > 2*maxAttackBoxOffset ||
			pose.Offset.Y < -2*maxAttackBoxOffset || pose.Offset.Y > 2*maxAttackBoxOffset ||
			pose.Offset.Z < -2*maxAttackBoxOffset || pose.Offset.Z > 2*maxAttackBoxOffset {
			return fmt.Errorf("invalid sweep pose %d for spatial attack %q", i, a.Name)
		}
		for _, box := range a.Boxes {
			if !validLocalAttackBox(box.Translate(pose.Offset)) {
				return fmt.Errorf("invalid hitbox at sweep pose %d for spatial attack %q", i, a.Name)
			}
		}
	}
	return nil
}

func validSceneName(name string) bool {
	return keys.Valid(name, 64) && name == strings.ToLower(name) && !strings.ContainsRune(name, '.')
}

func (d Definition) ValidPosition(feet Point) bool {
	return d.Bounds.Contains(feet) && d.Bounds.ContainsBox(d.Body.Bounds(feet))
}

// CanInteract uses the same authored space boundaries as replication. A
// protected volume may be used from inside, after movement authorizes entry.
func (d Definition) CanInteract(from, to Point, space uint32, radius int32) bool {
	if !from.Near(to, radius) || !d.ValidPosition(to) || d.Simulation.SpaceAt(to) != space {
		return false
	}
	for _, vault := range d.Vaults {
		if !(vault.Volume.Contains(from) && vault.Volume.Contains(to)) && vault.Volume.Crosses(from, to) {
			return false
		}
	}
	return true
}

func (a Attack) WorldBox(box Box, feet Point, direction byte) Box {
	return Between(feet.Add(rotate(box.Min, direction)), feet.Add(rotate(box.Max, direction)))
}

func (a Attack) WorldOrigin(feet Point, direction byte, body Cylinder) Point {
	origin := Point{Y: body.Height / 2}
	if a.Origin != nil {
		origin = *a.Origin
	}
	return feet.Add(rotate(origin, direction))
}

func rotate(p Point, direction byte) Point {
	switch direction {
	case 1:
		return Point{p.Z, p.Y, -p.X}
	case 2:
		return Point{-p.X, p.Y, -p.Z}
	case 3:
		return Point{-p.Z, p.Y, p.X}
	default:
		return p
	}
}
