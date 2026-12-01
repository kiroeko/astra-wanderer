package exploration

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const LootLifetime = 20 * time.Minute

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
	Reward    Drop            `json:"reward"`
	Guard     netcode.ActorID `json:"guard_actor"`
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
}

func (r GuardRewards) DefeatKey(guard netcode.ActorID) string {
	return fmt.Sprintf("%x", sha256.Sum256(fmt.Appendf(nil, "%s/%d/%d/%d", r.Room, r.Epoch, r.Tick, guard)))
}

func (m Layout) ResolveGuardRewards(batch netcode.RoomEvents, defeated uint32) (GuardRewards, error) {
	result := GuardRewards{Room: batch.Room, MapKey: m.Key, Epoch: batch.Epoch, Tick: batch.Tick, OccurredAt: batch.OccurredAt.UTC(),
		ExpiresAt: batch.OccurredAt.UTC().Add(LootLifetime)}
	type seenDefeat struct {
		position   Point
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
			if existing.position != defeat.position || existing.finisher != defeat.finisher || existing.worldLevel != defeat.worldLevel ||
				!slices.Equal(existing.credit, credited) {
				return GuardRewards{}, ErrDropConflict
			}
			continue
		}
		if seen == nil {
			seen = make(map[netcode.ActorID]seenDefeat)
		}
		seen[event.Target] = seenDefeat{position: defeat.position, finisher: defeat.finisher, worldLevel: defeat.worldLevel, credit: credited}
		result.Defeats = append(result.Defeats, GuardDefeat{Guard: event.Target, Spawn: m.guardSpawn(event.Target), Contributors: credited})
		if m.Drop == nil {
			continue
		}
		reward := m.GuardRewardAtLevel(*m.Drop, defeat.worldLevel)
		for _, member := range batch.Members {
			if member.Actor == 0 || member.State == netcode.MemberReserved ||
				m.DropAudience == DropForFinisher && member.Actor != defeat.finisher {
				continue
			}
			character := member.Principal
			key := fmt.Sprintf("%s/%d/%d/%d/%s", batch.Room, batch.Epoch, batch.Tick, event.Target, character)
			digest := sha256.Sum256([]byte(key))
			drop := PersonalDrop{ID: hex.EncodeToString(digest[:]), Character: character, Position: defeat.position, Reward: reward, Guard: event.Target}
			result.Drops = append(result.Drops, drop)
		}
	}
	return result, nil
}

func (m Layout) guardSpawn(actor netcode.ActorID) string {
	if actor >= combat.FirstGuardActor && uint64(actor-combat.FirstGuardActor) < uint64(len(m.GuardSpawnKeys)) {
		return m.GuardSpawnKeys[actor-combat.FirstGuardActor]
	}
	return ""
}

func (m Layout) CanPreviewGuardDrop(actor netcode.ActorID) bool {
	if m.Drop == nil || actor < combat.FirstGuardActor || uint64(actor-combat.FirstGuardActor) >= uint64(len(m.Guards)) {
		return false
	}
	ordinal := int(actor-combat.FirstGuardActor) + 1
	return !slices.ContainsFunc(m.CriticalEncounters, func(encounter CriticalEncounter) bool { return encounter.Guard == ordinal })
}
