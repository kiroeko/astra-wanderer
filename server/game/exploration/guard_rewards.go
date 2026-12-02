package exploration

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/keys"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	LootLifetime       = 20 * time.Minute
	BossRewardLifetime = 3 * time.Minute
)

const (
	DropForRoom     = "room"
	DropForFinisher = "finisher"
)

func validDropAudience(audience string) bool {
	return audience == "" || audience == DropForRoom || audience == DropForFinisher
}

func validGuardDrop(drop *Drop) bool {
	return drop == nil || validKey(drop.Item) && drop.Quantity >= 1 && drop.Quantity <= 10_000
}

var ErrDropConflict = errors.New("guard defeat repeats a personal drop with conflicting contents")

type PersonalDrop struct {
	ID        string          `json:"id"`
	Character string          `json:"character"`
	Position  Point           `json:"position"`
	Height    int32           `json:"height,omitempty"`
	Space     uint32          `json:"space,omitempty"`
	Direct    bool            `json:"direct,omitempty"`
	Reward    Drop            `json:"reward"`
	Guard     netcode.ActorID `json:"guard_actor"`
}

type BossDefeat struct {
	Guard      netcode.ActorID         `json:"guard_actor"`
	Position   netcode.SpatialPosition `json:"position"`
	Space      uint32                  `json:"space"`
	Characters []string                `json:"characters"`
	Reward     BossRewardRule          `json:"reward"`
}

// GuardDefeat records combat credit independently of who receives a reward.
type GuardDefeat struct {
	Guard        netcode.ActorID `json:"guard_actor"`
	Spawn        string          `json:"spawn,omitempty"`
	Contributors []string        `json:"contributors"`
}

// GuardRewards fixes eligibility and ownership at the defeat tick. Delivery
// may run later, possibly after the room or its simulation has disappeared.
type GuardRewards struct {
	Room       string         `json:"room"`
	MapKey     string         `json:"map_key"`
	WorldID    string         `json:"world_id,omitempty"`
	Epoch      uint64         `json:"room_epoch"`
	Tick       netcode.Tick   `json:"defeat_tick"`
	OccurredAt time.Time      `json:"occurred_at"`
	ExpiresAt  time.Time      `json:"expires_at"`
	Defeats    []GuardDefeat  `json:"defeats,omitempty"`
	Drops      []PersonalDrop `json:"drops"`
	Bosses     []BossDefeat   `json:"bosses,omitempty"`
}

func (r GuardRewards) DefeatKey(guard netcode.ActorID) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d/%d/%d", r.Room, r.Epoch, r.Tick, guard)))
}

func (m Layout) ResolveGuardRewards(batch netcode.RoomEvents, defeated uint32) (GuardRewards, error) {
	result := GuardRewards{Room: batch.Room, MapKey: m.Key, Epoch: batch.Epoch, Tick: batch.Tick, OccurredAt: batch.OccurredAt.UTC(),
		ExpiresAt: batch.OccurredAt.UTC().Add(LootLifetime)}
	type seenDefeat struct {
		position   netcode.SpatialPosition
		space      uint32
		finisher   netcode.ActorID
		worldLevel uint32
		credit     []string
	}
	var seen map[netcode.ActorID]seenDefeat
	for _, event := range batch.Events {
		if event.Kind != defeated || (len(event.Payload) == 0 && len(event.ServerData) == 0) {
			continue
		}
		defeat, ok := decodeGuardDefeat(event)
		if !ok {
			return GuardRewards{}, errors.New("invalid exploration defeat payload")
		}
		var credited []string
		for _, member := range batch.Members {
			if member.Actor != 0 && slices.Contains(defeat.participants, member.Actor) {
				credited = append(credited, member.Principal)
			}
		}
		if existing, ok := seen[event.Target]; ok {
			if existing.position != defeat.position || existing.space != defeat.space || existing.finisher != defeat.finisher || existing.worldLevel != defeat.worldLevel ||
				!slices.Equal(existing.credit, credited) {
				return GuardRewards{}, ErrDropConflict
			}
			continue
		}
		if seen == nil {
			seen = make(map[netcode.ActorID]seenDefeat)
		}
		seen[event.Target] = seenDefeat{position: defeat.position, space: defeat.space, finisher: defeat.finisher, worldLevel: defeat.worldLevel, credit: credited}
		result.Defeats = append(result.Defeats, GuardDefeat{Guard: event.Target, Spawn: m.guardSpawn(event.Target), Contributors: credited})
		if rule, boss := m.bossReward(event.Target); boss {
			fallen := BossDefeat{Guard: event.Target, Position: defeat.position, Space: defeat.space, Reward: rule}
			for _, member := range batch.Members {
				if member.Actor != 0 && member.State != netcode.MemberReserved {
					fallen.Characters = append(fallen.Characters, member.Principal)
				}
			}
			slices.Sort(fallen.Characters)
			fallen.Characters = slices.Compact(fallen.Characters)
			if len(fallen.Characters) > 0 {
				result.Bosses = append(result.Bosses, fallen)
			}
			continue
		}
		items := m.rollGuardLoot(event.Target, defeat.worldLevel, result.DefeatKey(event.Target))
		if len(items) == 0 {
			continue
		}
		critical := m.isCriticalGuard(event.Target)
		for _, member := range batch.Members {
			if member.Actor == 0 || member.State == netcode.MemberReserved ||
				m.DropAudience == DropForFinisher && member.Actor != defeat.finisher {
				continue
			}
			character := member.Principal
			for _, item := range items {
				key := fmt.Sprintf("%s/%d/%d/%d/%s/%s", batch.Room, batch.Epoch, batch.Tick, event.Target, character, item.Item)
				digest := sha256.Sum256([]byte(key))
				result.Drops = append(result.Drops, PersonalDrop{ID: hex.EncodeToString(digest[:]), Character: character,
					Position: Point{X: defeat.position.X, Z: defeat.position.Z}, Height: defeat.position.Y, Space: defeat.space,
					Reward: item.Drop, Direct: item.Direct || critical, Guard: event.Target})
			}
		}
	}
	return result, nil
}

func (m Layout) guardSpawn(actor netcode.ActorID) string {
	index := m.guardOrdinal(actor) - 1
	if index < 0 {
		return ""
	}
	if len(m.GuardSpawnKeys) != 0 || m.Spatial == nil {
		if index < len(m.GuardSpawnKeys) {
			return m.GuardSpawnKeys[index]
		}
		return ""
	}
	for _, region := range m.Spatial.Simulation.Regions {
		if index < len(region.Guards) {
			if key := region.Guards[index].Key; keys.Valid(key, 64) {
				return key
			}
			return ""
		}
		index -= len(region.Guards)
	}
	return ""
}

// HasGuardRewardSource checks the same authored name used on defeat receipts.
func (m Layout) HasGuardRewardSource(key string) bool {
	if len(m.GuardSpawnKeys) != 0 || m.Spatial == nil {
		return slices.Contains(m.GuardSpawnKeys, key)
	}
	return slices.Contains(m.DungeonGuardKeys(), key)
}

func (m Layout) CanPreviewGuardDrop(actor netcode.ActorID) bool {
	if m.Drop == nil || actor < combat.FirstGuardActor || uint64(actor-combat.FirstGuardActor) >= uint64(len(m.Guards)) {
		return false
	}
	_, boss := m.bossReward(actor)
	return !boss && m.guardLoot(actor) == nil && !m.isCriticalGuard(actor)
}

func (m Layout) isCriticalGuard(actor netcode.ActorID) bool {
	ordinal := m.guardOrdinal(actor)
	return slices.ContainsFunc(m.CriticalEncounters, func(encounter CriticalEncounter) bool { return encounter.Guard == ordinal })
}
