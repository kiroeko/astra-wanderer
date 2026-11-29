package backend

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

type hostPlacementLoad struct {
	connections int
	cpu, memory *float64
	high        bool
}

func (d *roomDirectory) placementLoad() hostPlacementLoad {
	if d.network == nil {
		return hostPlacementLoad{}
	}
	snapshot := d.snapshot()
	load := hostPlacementLoad{connections: d.network.PeerCount(), cpu: snapshot.System.CPUPercent}
	if memory := snapshot.System.Memory; memory != nil && memory.TotalBytes != 0 {
		used := memory.TotalBytes - min(memory.TotalBytes, memory.AvailableBytes)
		load.memory = new(100 * float64(used) / float64(memory.TotalBytes))
	}
	load.high = !d.placement.Placement.permits(load.cpu, load.memory)
	return load
}

type hostPlacementStatus struct {
	Node             roomdirectory.Node `json:"node"`
	Region           string             `json:"region"`
	Modes            []string           `json:"modes"`
	ModeFingerprints map[string]string  `json:"mode_fingerprints,omitempty"`
	Rooms            int                `json:"rooms"`
	RoomLimit        int                `json:"room_limit"`
	Connections      int                `json:"connections"`
	ConnectionLimit  int                `json:"connection_limit"`
	CPUPercent       *float64           `json:"cpu_percent,omitempty"`
	MemoryPercent    *float64           `json:"memory_percent,omitempty"`
	Draining         bool               `json:"draining"`
	Paused           bool               `json:"paused"`
	Overloaded       bool               `json:"overloaded"`
	LeaseUntil       time.Time          `json:"lease_until"`
}

// A nonempty mode queries only eligible destinations. The operator view uses
// the same directory and also shows why each live node may be excluded.
func (d *roomDirectory) placementStatuses(ctx context.Context, mode string) ([]hostPlacementStatus, error) {
	rows, err := d.store.db.QueryContext(ctx, `SELECT h.id, h.role, h.api_origin, h.udp_endpoint, h.direct_ip, h.udp_identity,
		h.region, h.mode_keys, h.mode_fingerprints, usage.rooms, h.max_rooms, h.connections, h.max_connections,
		h.cpu_percent, h.memory_percent, NOT h.accepts_rooms, h.placement_paused, h.load_high, h.lease_until
		FROM room_hosts h
		CROSS JOIN LATERAL (SELECT COUNT(*) AS rooms FROM hosted_rooms r WHERE r.host_id = h.id) usage
		WHERE h.role <> 'matchmaker' AND h.lease_until > statement_timestamp()
		AND ($1 = '' OR ($1 = ANY(h.mode_keys) AND COALESCE(h.mode_fingerprints ->> $1::text, '') = $2
			AND h.accepts_rooms AND NOT h.placement_paused AND NOT h.load_high
			AND usage.rooms < h.max_rooms AND h.connections < h.max_connections))
		ORDER BY h.id`, mode, d.modeFingerprints[mode])
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	scanner := pgtype.NewMap()
	results := make([]hostPlacementStatus, 0)
	for rows.Next() {
		var host hostPlacementStatus
		var fingerprints []byte
		if err := rows.Scan(&host.Node.ID, &host.Node.Role, &host.Node.API, &host.Node.UDP, &host.Node.DirectIP, &host.Node.UDPIdentity,
			&host.Region, scanner.SQLScanner(&host.Modes), &fingerprints, &host.Rooms, &host.RoomLimit, &host.Connections, &host.ConnectionLimit,
			&host.CPUPercent, &host.MemoryPercent, &host.Draining, &host.Paused, &host.Overloaded, &host.LeaseUntil); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(fingerprints, &host.ModeFingerprints); err != nil {
			return nil, err
		}
		results = append(results, host)
	}
	return results, rows.Err()
}

func (d *roomDirectory) allocationHosts(ctx context.Context, request HostPlacementRequest) ([]roomdirectory.Node, error) {
	statuses, err := d.placementStatuses(ctx, request.Mode)
	if err != nil {
		return nil, err
	}
	candidates := make([]HostCandidate, 0, len(statuses))
	for _, status := range statuses {
		candidates = append(candidates, HostCandidate{
			Node: status.Node, Region: status.Region, Rooms: status.Rooms, RoomLimit: status.RoomLimit,
			Connections: status.Connections, ConnectionLimit: status.ConnectionLimit,
			CPUPercent: status.CPUPercent, MemoryPercent: status.MemoryPercent,
		})
	}
	if len(candidates) == 0 {
		return nil, nil
	}
	return selectPlacementHosts(ctx, d.node.ID, request, candidates, d.placement.SelectHost)
}

type hostPlacementChange struct {
	Paused *bool `json:"paused"`
}

func (d *roomDirectory) setPlacementPaused(ctx context.Context, operator, node string, paused bool) error {
	_, err := InTx(ctx, d.store, func(tx *sql.Tx) (struct{}, error) {
		var accepts, previous bool
		err := tx.QueryRowContext(ctx, `SELECT accepts_rooms, placement_paused FROM room_hosts
			WHERE id = $1 AND role <> 'matchmaker' AND lease_until > clock_timestamp() FOR UPDATE`, node).Scan(&accepts, &previous)
		if IsMissing(err) {
			return struct{}{}, ErrNotFound
		}
		if err != nil {
			return struct{}{}, err
		}
		if !accepts {
			return struct{}{}, ErrConflict
		}
		if previous == paused {
			return struct{}{}, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE room_hosts SET placement_paused = $2 WHERE id = $1`, node, paused); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writeCompletedAudit(ctx, tx, operator, "set_host_placement_pause", node, hostPlacementChange{Paused: &paused})
	})
	return err
}

func (a *API) registerHostPlacement() {
	a.operator("GET /v1/admin/host/placement", "metrics.read", func(w http.ResponseWriter, r *http.Request, _ Identity) error {
		result := struct {
			Cluster bool                  `json:"cluster"`
			Hosts   []hostPlacementStatus `json:"hosts"`
		}{Hosts: []hostPlacementStatus{}}
		if d := a.rooms.directory; d != nil {
			hosts, err := d.placementStatuses(r.Context(), "")
			if err != nil {
				return err
			}
			result.Cluster, result.Hosts = true, hosts
		}
		return Respond(w, result, nil)
	})
	a.operator("PUT /v1/admin/host/placement/{node}", "nodes.placement", func(w http.ResponseWriter, r *http.Request, user Identity) error {
		d := a.rooms.directory
		if d == nil {
			return ErrNotFound
		}
		node := r.PathValue("node")
		var input hostPlacementChange
		if !ValidKey(node, 64) || ReadJSON(w, r, &input) != nil || input.Paused == nil {
			return ErrInvalid
		}
		return emptyResponse(w, d.setPlacementPaused(r.Context(), user.ID, node, *input.Paused))
	})
}
