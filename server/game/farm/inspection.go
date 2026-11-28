package farm

import (
	"encoding/json"
	"strconv"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

// ProjectInspection intentionally excludes every player's identity and inventory.
func ProjectInspection(source netcode.RoomInspectionSource) (map[string]any, error) {
	plots := make(map[string]any, PlotCount)
	for number := 1; number <= PlotCount; number++ {
		id := strconv.Itoa(number)
		data, planted := source.PublicRecord(Collection, id)
		plot := map[string]any{"planted": planted}
		if planted {
			var status struct {
				ReadyAt time.Time `json:"ready_at"`
			}
			if err := json.Unmarshal(data, &status); err != nil {
				return nil, err
			}
			plot["ready_at"] = status.ReadyAt.UTC().Format(time.RFC3339Nano)
		}
		plots[id] = plot
	}
	return map[string]any{"plots": plots}, nil
}
