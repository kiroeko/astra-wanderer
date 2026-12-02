package exploration

import (
	"encoding/binary"
	"fmt"
)

const WorldRankSignal = "exploration.world-rank"

// EncounterScaling tunes a new guard encounter. All increments are relative
// to its authored solo, rank-one stats, in whole percentage points.
type EncounterScaling struct {
	HealthPerLevel       uint32 `json:"health_per_level"`
	DamagePerLevel       uint32 `json:"damage_per_level"`
	DropPerLevel         uint32 `json:"drop_per_level"`
	HealthPerExtraPlayer uint32 `json:"health_per_extra_player"`
	DamagePerExtraPlayer uint32 `json:"damage_per_extra_player"`
}

func DefaultEncounterScaling() EncounterScaling {
	return EncounterScaling{HealthPerLevel: 25, DamagePerLevel: 15, DropPerLevel: 50, HealthPerExtraPlayer: 30}
}

func (s EncounterScaling) Validate() error {
	if max(s.HealthPerLevel, s.DamagePerLevel, s.DropPerLevel, s.HealthPerExtraPlayer, s.DamagePerExtraPlayer) > 100 {
		return fmt.Errorf("encounter scaling increments must be between 0 and 100 percentage points")
	}
	return nil
}

func (s EncounterScaling) CombatPercent(level, players uint32) (health, damage uint32) {
	levels, teammates := level-1, players-1
	return 100 + levels*s.HealthPerLevel + teammates*s.HealthPerExtraPlayer,
		100 + levels*s.DamagePerLevel + teammates*s.DamagePerExtraPlayer
}

func (m Layout) GuardRewardAtLevel(drop Drop, level uint32) Drop {
	if m.EncounterScaling != nil {
		percent := int64(100 + (level-1)*m.EncounterScaling.DropPerLevel)
		drop.Quantity = min(10_000, (drop.Quantity*percent+50)/100)
	}
	return drop
}

type WorldRank struct {
	Revision uint64
	Level    uint32
}

func (r WorldRank) Valid() bool { return r.Revision > 0 && ValidWorldLevel(r.Level) }

func ValidWorldLevel(level uint32) bool { return level >= 1 && level <= MaxWorldLevel }

const worldRankBytes = 12

func (r WorldRank) Encode() []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(make([]byte, 0, worldRankBytes), r.Revision), r.Level)
}

func DecodeWorldRank(data []byte) (WorldRank, bool) {
	if len(data) != worldRankBytes {
		return WorldRank{}, false
	}
	rank := WorldRank{Revision: binary.LittleEndian.Uint64(data), Level: binary.LittleEndian.Uint32(data[8:])}
	return rank, rank.Valid()
}
