package farm

import (
	"bytes"
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestFarmInspectionExcludesPlanter(t *testing.T) {
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	server, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	room, err := server.AddRoom("farm-inspect", netcode.RoomOptions{
		Config: netcode.DefaultRoomConfig(), NewWorld: NewWorld, InspectState: ProjectInspection,
		StateGraphs: []*netcode.StateGraph{FarmGraphSchema},
		Initial:     []byte(`{"plots":{"1":{"planter":"hidden-character-id","ready_at":"2026-11-28T13:30:00+08:00"}}}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	view, err := room.Inspect(true)
	if err != nil || !view.StateAvailable || view.RecordCount != 5 || bytes.Contains(view.State, []byte("hidden-character-id")) ||
		bytes.Contains(view.State, []byte(`"planter"`)) || len(view.Truncated) != 0 {
		t.Fatalf("farm inspection exposed the planter or failed: %s %v", view.State, err)
	}
	var state struct {
		Plots map[string]struct {
			Planted bool
			ReadyAt string `json:"ready_at"`
		}
	}
	if err := json.Unmarshal(view.State, &state); err != nil || len(state.Plots) != PlotCount || !state.Plots["1"].Planted ||
		state.Plots["1"].ReadyAt != "2026-11-28T05:30:00Z" || state.Plots["2"].Planted || state.Plots["2"].ReadyAt != "" {
		t.Fatalf("farm inspection lost plot status: %s %v", view.State, err)
	}
}
