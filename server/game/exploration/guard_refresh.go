package exploration

import (
	"encoding/binary"
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const MaxGuardRefreshSeconds = 86_400

// GuardCooldown is the remaining simulation time of an authored spawn when
// a fresh instance starts. The durable spawn key is resolved before the tick.
type GuardCooldown struct {
	Spawn uint32
	Ticks uint32
}

func (m Layout) validateGuardSpawnKeys() error {
	if len(m.GuardSpawnKeys) == 0 && m.OrdinaryGuardRespawnSeconds == 0 {
		return nil
	}
	if len(m.GuardSpawnKeys) != m.DungeonGuardCount() {
		return fmt.Errorf("exploration map %q requires one spawn key per guard", m.Key)
	}
	seen := make(map[string]bool, len(m.GuardSpawnKeys))
	for _, key := range m.GuardSpawnKeys {
		if !validKey(key) || seen[key] {
			return fmt.Errorf("invalid or repeated guard spawn key %q in %q", key, m.Key)
		}
		seen[key] = true
	}
	return nil
}

// EncodeRoomStart records the committed rank and the spawn cooldowns on the
// first tick so replay can use the same input without reading persistence.
func EncodeRoomStart(rank WorldRank, cooldowns []GuardCooldown) []byte {
	output := rank.Encode()
	for _, cooldown := range cooldowns {
		output = binary.LittleEndian.AppendUint16(output, uint16(cooldown.Spawn))
		output = binary.LittleEndian.AppendUint32(output, cooldown.Ticks)
	}
	return output
}

func (m Layout) DecodeRoomStart(data []byte, rate uint32) (WorldRank, []GuardCooldown, error) {
	if len(data) < worldRankBytes {
		return WorldRank{}, nil, netcode.ErrInvalidWorldState
	}
	rank, valid := DecodeWorldRank(data[:worldRankBytes])
	data = data[worldRankBytes:]
	guardCount := m.DungeonGuardCount()
	if !valid || m.OrdinaryGuardRespawnSeconds == 0 && len(data) != 0 || len(data)%6 != 0 || len(data)/6 > guardCount {
		return WorldRank{}, nil, netcode.ErrInvalidWorldState
	}
	seen := make(map[uint32]bool, len(data)/6)
	for _, encounter := range m.CriticalEncounters {
		seen[uint32(encounter.Guard)] = true
	}
	output := make([]GuardCooldown, 0, len(data)/6)
	for len(data) > 0 {
		spawn := uint32(binary.LittleEndian.Uint16(data))
		ticks := binary.LittleEndian.Uint32(data[2:])
		if spawn == 0 || int(spawn) > guardCount || seen[spawn] || ticks == 0 || ticks > MaxGuardRefreshSeconds*rate {
			return WorldRank{}, nil, netcode.ErrInvalidWorldState
		}
		seen[spawn] = true
		output = append(output, GuardCooldown{spawn, ticks})
		data = data[6:]
	}
	return rank, output, nil
}
