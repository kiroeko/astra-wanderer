package exploration

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const LootLifetime = 20 * time.Minute

var ErrDropConflict = errors.New("guard defeat repeats a personal drop with conflicting contents")

type PersonalDrop struct {
	ID        string          `json:"id"`
	Character string          `json:"character"`
	Position  Point           `json:"position"`
	Reward    Drop            `json:"reward"`
	Guard     netcode.ActorID `json:"guard_actor"`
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
	Drops      []PersonalDrop `json:"drops"`
}

func ResolveGuardRewards(batch netcode.RoomEvents, defeated uint32, reward Drop, mapKey string) (GuardRewards, error) {
	reward.Experience = 0
	result := GuardRewards{Room: batch.Room, MapKey: mapKey, Epoch: batch.Epoch, Tick: batch.Tick, OccurredAt: batch.OccurredAt.UTC(),
		ExpiresAt: batch.OccurredAt.UTC().Add(LootLifetime)}
	var seen map[string]PersonalDrop
	for _, event := range batch.Events {
		if event.Kind != defeated || (len(event.Payload) == 0 && len(event.ServerData) == 0) {
			continue
		}
		position, contributors, ok := decodeGuardDefeat(event)
		if !ok {
			return GuardRewards{}, errors.New("invalid exploration defeat payload")
		}
		for _, member := range batch.Members {
			if !slices.Contains(contributors, member.Actor) {
				continue
			}
			key := fmt.Sprintf("%s/%d/%d/%d/%s", batch.Room, batch.Epoch, batch.Tick, event.Target, member.Principal)
			digest := sha256.Sum256([]byte(key))
			drop := PersonalDrop{ID: hex.EncodeToString(digest[:]), Character: member.Principal, Position: position, Reward: reward, Guard: event.Target}
			if existing, ok := seen[drop.ID]; ok {
				if existing != drop {
					return GuardRewards{}, ErrDropConflict
				}
				continue
			}
			if seen == nil {
				seen = make(map[string]PersonalDrop)
			}
			seen[drop.ID] = drop
			result.Drops = append(result.Drops, drop)
		}
	}
	return result, nil
}
