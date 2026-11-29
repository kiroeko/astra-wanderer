package backend

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

// HostPlacementConfig describes this host's location and resource limits for
// accepting new rooms. A zero threshold disables that resource check.
type HostPlacementConfig struct {
	Region           string  `json:"region,omitempty"`
	MaxCPUPercent    float64 `json:"max_cpu_percent,omitempty"`
	MaxMemoryPercent float64 `json:"max_memory_percent,omitempty"`
}

func (c HostPlacementConfig) Validate() error {
	if c.Region != "" && !ValidKey(c.Region, 24) {
		return fmt.Errorf("placement region must be a key of up to 24 characters: %w", ErrInvalid)
	}
	if !(c.MaxCPUPercent >= 0 && c.MaxCPUPercent <= 100) ||
		!(c.MaxMemoryPercent >= 0 && c.MaxMemoryPercent <= 100) {
		return fmt.Errorf("placement CPU and memory thresholds must be within 0–100: %w", ErrInvalid)
	}
	return nil
}

func (c HostPlacementConfig) permits(cpu, memory *float64) bool {
	return (c.MaxCPUPercent == 0 || cpu == nil || *cpu < c.MaxCPUPercent) &&
		(c.MaxMemoryPercent == 0 || memory == nil || *memory < c.MaxMemoryPercent)
}

type HostPlacementRequest struct {
	Mode            string
	PreferredRegion string
}

// HostCandidate is an eligible host's snapshot. Resource readings may be
// absent when the platform cannot measure them.
type HostCandidate struct {
	Node                         roomdirectory.Node
	Region                       string
	Rooms, RoomLimit             int
	Connections, ConnectionLimit int
	CPUPercent, MemoryPercent    *float64
}

// HostPlacementPolicy orders or narrows the eligible host IDs. It is trusted,
// in-process code and should return promptly without side effects. An empty
// result leaves no destination. The platform resolves the selected IDs.
type HostPlacementPolicy func(context.Context, HostPlacementRequest, []HostCandidate) ([]string, error)

func selectPlacementHosts(ctx context.Context, localID string, request HostPlacementRequest,
	candidates []HostCandidate, policy HostPlacementPolicy) ([]roomdirectory.Node, error) {
	ordered := slices.Clone(candidates)
	if policy == nil {
		slices.SortFunc(ordered, func(a, b HostCandidate) int {
			if request.PreferredRegion != "" {
				aPreferred, bPreferred := a.Region == request.PreferredRegion, b.Region == request.PreferredRegion
				if aPreferred != bPreferred {
					if aPreferred {
						return -1
					}
					return 1
				}
			}
			aLocal, bLocal := a.Node.ID == localID, b.Node.ID == localID
			return cmp.Or(
				cmp.Compare(int64(a.Rooms)*int64(b.RoomLimit), int64(b.Rooms)*int64(a.RoomLimit)),
				cmp.Compare(int64(a.Connections)*int64(b.ConnectionLimit), int64(b.Connections)*int64(a.ConnectionLimit)),
				cmp.Compare(localRank(aLocal), localRank(bLocal)),
				cmp.Compare(a.Node.ID, b.Node.ID),
			)
		})
		hosts := make([]roomdirectory.Node, 0, len(ordered))
		for _, candidate := range ordered {
			hosts = append(hosts, candidate.Node)
		}
		return hosts, nil
	}

	byID := make(map[string]roomdirectory.Node, len(ordered))
	for i := range ordered {
		candidate := &ordered[i]
		byID[candidate.Node.ID] = candidate.Node
		if candidate.CPUPercent != nil {
			candidate.CPUPercent = new(*candidate.CPUPercent)
		}
		if candidate.MemoryPercent != nil {
			candidate.MemoryPercent = new(*candidate.MemoryPercent)
		}
	}
	ids, err := callHostPlacement(ctx, policy, request, ordered)
	if err != nil {
		return nil, err
	}
	hosts := make([]roomdirectory.Node, 0, len(ids))
	for _, id := range ids {
		host, eligible := byID[id]
		if !eligible {
			return nil, fmt.Errorf("placement policy returned an unavailable or duplicate host %q: %w", id, ErrInvalid)
		}
		hosts = append(hosts, host)
		delete(byID, id)
	}
	return hosts, nil
}

func callHostPlacement(ctx context.Context, policy HostPlacementPolicy, request HostPlacementRequest,
	candidates []HostCandidate) (ids []string, err error) {
	defer func() {
		if recover() != nil {
			err = fmt.Errorf("host placement policy panicked: %w", roomdirectory.ErrUnavailable)
		}
	}()
	return policy(ctx, request, candidates)
}

func localRank(local bool) int {
	if local {
		return 0
	}
	return 1
}
