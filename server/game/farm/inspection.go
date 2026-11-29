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
		data, planted := source.PublicRecord(FarmGraphCollection, Mode+"."+cropNodeID(id)+".ready_at")
		plot := map[string]any{"planted": planted}
		if planted {
			var readyAt time.Time
			if err := json.Unmarshal(data, &readyAt); err != nil {
				return nil, err
			}
			plot["ready_at"] = readyAt.UTC().Format(time.RFC3339Nano)
		}
		plots[id] = plot
	}
	return map[string]any{"plots": plots}, nil
}
