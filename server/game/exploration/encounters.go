package exploration

import (
	"encoding/json"
	"fmt"
	"slices"
)

// CriticalEncounter binds a durable completion key to an authored guard.
// Guard is the one-based ordinal in the map's guards list. Key stays stable
// even when the authored guard's placement changes.
type CriticalEncounter struct {
	Key   string `json:"key"`
	Guard int    `json:"guard"`
}

func (m Layout) validateCriticalEncounters() error {
	keys := make(map[string]bool, len(m.CriticalEncounters))
	guards := make(map[int]bool, len(m.CriticalEncounters))
	for _, encounter := range m.CriticalEncounters {
		if m.Drop == nil || !validKey(encounter.Key) || encounter.Guard < 1 || encounter.Guard > len(m.Guards) ||
			keys[encounter.Key] || guards[encounter.Guard] {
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
