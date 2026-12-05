package exploration

import (
	"encoding/binary"
	"fmt"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const (
	MaxGuardRefreshSeconds            = 86_400
	GuardPermanentlyDefeated   uint32 = ^uint32(0)
	GuardSpawnActivationSignal        = "exploration.guard_activation"
)

// GuardCooldown is the remaining simulation time of an authored spawn when
// a fresh instance starts. The durable spawn key is resolved before the tick.
type GuardCooldown struct {
	Spawn      uint32
	Ticks      uint32
	Activation *uint32 // Milliseconds until an authored gate opens, including zero for immediate activation.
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
		if cooldown.Activation != nil {
			output = append(output, 1)
			output = append(output, cooldown.EncodeActivation()...)
			continue
		}
		output = append(output, 0)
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
	if !valid || !m.TracksGuardDefeats() && len(data) != 0 || len(data)%7 != 0 || len(data)/7 > 2*guardCount {
		return WorldRank{}, nil, netcode.ErrInvalidWorldState
	}
	seen := make(map[uint32]bool, len(data)/7)
	for _, encounter := range m.CriticalEncounters {
		seen[uint32(encounter.Guard)] = true
	}
	activated := make(map[uint32]bool, len(m.GuardSpawns))
	output := make([]GuardCooldown, 0, len(data)/7)
	for len(data) > 0 {
		kind, state := data[0], data[1:7]
		data = data[7:]
		if kind == 1 {
			gate, valid := m.DecodeGuardActivation(state)
			if !valid || activated[gate.Spawn] {
				return WorldRank{}, nil, netcode.ErrInvalidWorldState
			}
			activated[gate.Spawn] = true
			output = append(output, gate)
			continue
		}
		spawn := uint32(binary.LittleEndian.Uint16(state))
		ticks := binary.LittleEndian.Uint32(state[2:])
		if kind != 0 || spawn == 0 || int(spawn) > guardCount || seen[spawn] || ticks == 0 {
			return WorldRank{}, nil, netcode.ErrInvalidWorldState
		}
		seconds, permanent := m.GuardRespawn(spawn)
		if m.IsBossSpawn(spawn) {
			seconds, permanent = uint32((BossRewardLifetime+BossRespawnDelay)/time.Second), false
		}
		if ticks == GuardPermanentlyDefeated && !permanent ||
			ticks != GuardPermanentlyDefeated && (seconds == 0 || ticks > seconds*rate) {
			return WorldRank{}, nil, netcode.ErrInvalidWorldState
		}
		seen[spawn] = true
		output = append(output, GuardCooldown{Spawn: spawn, Ticks: ticks})
	}
	return rank, output, nil
}

func (cooldown GuardCooldown) EncodeActivation() []byte {
	output := binary.LittleEndian.AppendUint16(nil, uint16(cooldown.Spawn))
	return binary.LittleEndian.AppendUint32(output, *cooldown.Activation)
}

func (m Layout) DecodeGuardActivation(data []byte) (GuardCooldown, bool) {
	if len(data) != 6 {
		return GuardCooldown{}, false
	}
	spawn := uint32(binary.LittleEndian.Uint16(data))
	millis := binary.LittleEndian.Uint32(data[2:])
	rule := m.GuardSpawnRule(spawn)
	if !rule.NeedsActivation() || millis > rule.InitialDelaySeconds*1_000 {
		return GuardCooldown{}, false
	}
	return GuardCooldown{Spawn: spawn, Activation: &millis}, true
}
