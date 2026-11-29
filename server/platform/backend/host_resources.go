package backend

import (
	"fmt"
	"io"
	"net/http"

	"github.com/kiroeko/astra-wanderer/server/platform/core/hoststats"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type hostResourcesView struct {
	Node                 roomdirectory.Node `json:"node"`
	TransportConnections int                `json:"transport_connections"`
	hoststats.Snapshot
}

func (a *API) registerHostResources() {
	a.operator("GET /v1/admin/host/resources", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		if forwarded, err := a.routeHost(w, r, r.URL.Query().Get("node")); forwarded || err != nil {
			return err
		}
		return Respond(w, hostResourcesView{Node: a.rooms.node, TransportConnections: a.rooms.peerCount(),
			Snapshot: a.hostResources.Snapshot()}, nil)
	})
	a.operator("GET /v1/admin/host/resources/nodes", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		nodes, err := a.hostNodes(r.Context())
		return Respond(w, nodes, err)
	})
}

func writeHostResourcesMetrics(w io.Writer, sample hoststats.Snapshot, peers int) {
	fmt.Fprintf(w, "# TYPE astra_process_id gauge\nastra_process_id %d\n"+
		"# TYPE astra_transport_connections gauge\nastra_transport_connections %d\n", sample.Process.ID, peers)
	if value := sample.Process.CPUSeconds; value != nil {
		fmt.Fprintf(w, "# TYPE astra_process_cpu_seconds_total counter\nastra_process_cpu_seconds_total %g\n", *value)
	}
	if value := sample.Process.WorkingSetBytes; value != nil {
		fmt.Fprintf(w, "# TYPE astra_process_working_set_bytes gauge\nastra_process_working_set_bytes %d\n", *value)
	}
	if value := sample.Process.CPUPercent; value != nil {
		fmt.Fprintf(w, "# TYPE astra_process_cpu_utilization_ratio gauge\nastra_process_cpu_utilization_ratio %g\n", *value/100)
	}
	if value := sample.System.CPUPercent; value != nil {
		fmt.Fprintf(w, "# TYPE astra_host_cpu_utilization_ratio gauge\nastra_host_cpu_utilization_ratio %g\n", *value/100)
	}
	if memory := sample.System.Memory; memory != nil {
		fmt.Fprintf(w, "# TYPE astra_host_memory_total_bytes gauge\nastra_host_memory_total_bytes %d\n"+
			"# TYPE astra_host_memory_available_bytes gauge\nastra_host_memory_available_bytes %d\n", memory.TotalBytes, memory.AvailableBytes)
	}
}
