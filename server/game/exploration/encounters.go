package exploration

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

const EncounterResetSignal = "exploration.encounter-reset"

// EncounterResetPayload identifies the exact defeat to undo for each guard.
func EncounterResetPayload(tick netcode.Tick, guards []netcode.ActorID) []byte {
	payload := binary.LittleEndian.AppendUint64(make([]byte, 0, 8+4*len(guards)), uint64(tick))
	for _, guard := range guards {
		payload = binary.LittleEndian.AppendUint32(payload, uint32(guard))
	}
	return payload
}

func DecodeEncounterReset(payload []byte) (netcode.Tick, []netcode.ActorID, bool) {
	if len(payload) < 12 || len(payload) > 8+4*netcode.MaxRoomActors || (len(payload)-8)%4 != 0 {
		return 0, nil, false
	}
	tick := netcode.Tick(binary.LittleEndian.Uint64(payload))
	if tick == 0 {
		return 0, nil, false
	}
	guards := make([]netcode.ActorID, (len(payload)-8)/4)
	for i := range guards {
		guards[i] = netcode.ActorID(binary.LittleEndian.Uint32(payload[8+4*i:]))
	}
	return tick, guards, true
}

// CriticalEncounter binds a durable completion key to an authored guard.
// Guard is the one-based ordinal in the map's guards list. Key stays stable
// even when the authored guard's placement changes.
type CriticalEncounter struct {
	Key          string `json:"key"`
	Guard        int    `json:"guard"`
	Reward       *Drop  `json:"reward,omitempty"`
	DropAudience string `json:"drop_audience,omitempty"`
	Delivery     string `json:"delivery,omitempty"`
}

const (
	EncounterInventory = "inventory"
	EncounterGround    = "ground"
)

// MinimumGuardSlots leaves space for each kind of guard authored on this map.
// Larger groups share the configured active budget as players approach them.
func (m Layout) MinimumGuardSlots() int {
	if m.Dungeon != nil && !m.Dungeon.StreamMap {
		return m.DungeonGuardCount()
	}
	if m.Spatial != nil && m.Spatial.Simulation.GuardCount() == 0 || m.Spatial == nil && len(m.Guards) == 0 {
		return 0
	}
	if len(m.CriticalEncounters) > 0 && len(m.CriticalEncounters) < len(m.Guards) {
		return 2
	}
	return 1
}

func (m Layout) validateCriticalEncounters() error {
	keys := make(map[string]bool, len(m.CriticalEncounters))
	guards := make(map[int]bool, len(m.CriticalEncounters))
	for _, encounter := range m.CriticalEncounters {
		if !validKey(encounter.Key) || encounter.Guard < 1 || encounter.Guard > len(m.Guards) ||
			keys[encounter.Key] || guards[encounter.Guard] || !validGuardDrop(encounter.Reward) || !validDropAudience(encounter.DropAudience) ||
			encounter.Delivery != "" && encounter.Delivery != EncounterInventory && encounter.Delivery != EncounterGround ||
			encounter.Delivery == EncounterGround && encounter.Reward == nil && m.Drop == nil {
			return fmt.Errorf("invalid or repeated critical encounter %q in %q", encounter.Key, m.Key)
		}
		keys[encounter.Key], guards[encounter.Guard] = true, true
	}
	return nil
}

// CompletedEncounterGuards maps persisted completion keys back to the
// current map's authored guard ordinals. Removed encounters stay in the save.
func (m Layout) CompletedEncounterGuards(data []byte) (map[uint32]bool, error) {
	if len(m.CriticalEncounters) == 0 {
		return nil, nil
	}
	var document struct {
		Completed map[string][]string `json:"completed_encounters"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, err
	}
	completed := make(map[uint32]bool)
	keys := document.Completed[m.Key]
	for _, encounter := range m.CriticalEncounters {
		if slices.Contains(keys, encounter.Key) {
			completed[uint32(encounter.Guard)] = true
		}
	}
	return completed, nil
}
