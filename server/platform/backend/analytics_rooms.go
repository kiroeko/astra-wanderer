package backend

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"
)

// LocalRoomAnalyticsFailures counts failed standalone telemetry writes in
// this process. They never affect the result of room creation or closure.
func (r *Rooms) LocalRoomAnalyticsFailures() uint64 { return r.analyticsFailures.Load() }

func (r *Rooms) recordLocalRoomAnalytics(ctx context.Context, item roomInstance, kind string) {
	// Runs only on the control path, never on a simulation goroutine.
	work, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	properties, _ := json.Marshal(struct {
		Host     string `json:"host"`
		Source   string `json:"source"`
		TopLevel bool   `json:"top_level"`
	}{Host: r.node.ID, Source: "local", TopLevel: item.parentRoom == ""})
	id := item.room.Name()
	if _, err := r.store.trackAnalytics(work, AnalyticsEvent{Kind: kind, Key: id, Room: id, Mode: item.definition.Mode, Properties: properties}); err != nil {
		r.analyticsFailures.Add(1)
		slog.Warn("Standalone room analytics could not commit", "room", id, "kind", kind, "error", err)
	}
}
