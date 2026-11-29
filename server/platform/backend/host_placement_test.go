package backend

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"testing"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestHostPlacementDefaultOrder(t *testing.T) {
	candidate := func(id, region string, rooms, roomLimit, peers, peerLimit int) HostCandidate {
		return HostCandidate{Node: roomdirectory.Node{ID: id}, Region: region, Rooms: rooms, RoomLimit: roomLimit,
			Connections: peers, ConnectionLimit: peerLimit}
	}
	candidates := []HostCandidate{
		candidate("near-z", "east", 4, 16, 1, 8),
		candidate("far-roomier", "west", 20, 80, 40, 80),
		candidate("near-b", "east", 1, 4, 2, 8),
		candidate("far-light", "west", 0, 64, 0, 80),
		candidate("near-busy", "east", 30, 64, 0, 80),
		candidate("local", "east", 8, 32, 2, 16),
		candidate("near-a", "east", 2, 8, 1, 8),
	}
	ids := func(hosts []roomdirectory.Node) []string {
		order := make([]string, 0, len(hosts))
		for _, host := range hosts {
			order = append(order, host.ID)
		}
		return order
	}
	for _, example := range []struct {
		preferred string
		want      []string
	}{
		{"east", []string{"local", "near-a", "near-z", "near-b", "near-busy", "far-light", "far-roomier"}},
		{"missing-region", []string{"far-light", "local", "near-a", "near-z", "near-b", "far-roomier", "near-busy"}},
	} {
		hosts, err := selectPlacementHosts(t.Context(), "local", HostPlacementRequest{Mode: "arena", PreferredRegion: example.preferred}, candidates, nil)
		if order := ids(hosts); err != nil || !slices.Equal(order, example.want) {
			t.Fatalf("placement for %q gave %v, %v; want %v", example.preferred, order, err, example.want)
		}
	}
	if candidates[0].Node.ID != "near-z" {
		t.Fatal("sorting changed the caller's candidate order")
	}
}

func TestHostPlacementCustomPolicyKeepsDirectoryAuthority(t *testing.T) {
	request := HostPlacementRequest{Mode: "arena", PreferredRegion: "west"}
	first := roomdirectory.Node{ID: "first", API: "https://first.invalid", UDP: "127.0.0.1:1002"}
	second := roomdirectory.Node{ID: "second", API: "https://second.invalid", UDP: "127.0.0.1:1003"}
	candidates := []HostCandidate{{Node: first}, {Node: second, RoomLimit: 12, CPUPercent: new(45.5), MemoryPercent: new(53.25)}}
	unavailable := errors.New("policy service unavailable")
	for _, test := range []struct {
		name           string
		selected       []string
		returned, want error
		panics         bool
	}{
		{name: "reorders", selected: []string{second.ID, first.ID}},
		{name: "narrows selection", selected: []string{second.ID}},
		{name: "rejects all"},
		{name: "rejects invented IDs", selected: []string{second.ID, "invented"}, want: ErrInvalid},
		{name: "rejects duplicates", selected: []string{second.ID, second.ID}, want: ErrInvalid},
		{name: "propagates errors", returned: unavailable, want: unavailable},
		{name: "contains panic", want: roomdirectory.ErrUnavailable, panics: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			hosts, err := selectPlacementHosts(t.Context(), first.ID, request, candidates,
				func(ctx context.Context, input HostPlacementRequest, eligible []HostCandidate) ([]string, error) {
					if ctx != t.Context() || input != request || eligible[1].RoomLimit != 12 {
						t.Fatalf("unexpected policy input: request=%+v, hosts=%+v", input, eligible)
					}
					// Policy input must be independent of the server's routing data.
					eligible[1].Node.API = "https://mutated.invalid"
					*eligible[1].CPUPercent = 0
					*eligible[1].MemoryPercent = 0
					if test.panics {
						panic("private fixture payload")
					}
					return test.selected, test.returned
				})
			if !errors.Is(err, test.want) {
				t.Fatalf("unexpected result error %v, want %v", err, test.want)
			}
			if err != nil && strings.Contains(err.Error(), "private fixture payload") {
				t.Fatal("the policy panic value escaped through the placement error")
			}
			if test.want == nil {
				want := []roomdirectory.Node{second, first}
				if !slices.Equal(hosts, want[:len(test.selected)]) {
					t.Fatalf("policy did not select original endpoints: %+v", hosts)
				}
			} else if len(hosts) != 0 {
				t.Fatalf("invalid selection exposed a partial result: %+v", hosts)
			}
			if candidates[1].Node != second || *candidates[1].CPUPercent != 45.5 || *candidates[1].MemoryPercent != 53.25 {
				t.Fatal("policy changed the original directory snapshot")
			}
		})
	}
}

func TestHostPlacementThresholds(t *testing.T) {
	config := HostPlacementConfig{Region: "east-1", MaxCPUPercent: 75, MaxMemoryPercent: 85}
	if err := config.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []HostPlacementConfig{
		{Region: "invalid region"}, {MaxCPUPercent: -1}, {MaxCPUPercent: 101},
		{MaxCPUPercent: math.NaN()}, {MaxMemoryPercent: math.Inf(1)},
	} {
		if err := invalid.Validate(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid placement config accepted: %+v, %v", invalid, err)
		}
	}
	if !config.permits(nil, nil) || !config.permits(new(74.5), new(84.5)) ||
		config.permits(new(75.0), nil) || config.permits(nil, new(85.0)) ||
		!(HostPlacementConfig{}).permits(new(100.0), new(100.0)) {
		t.Fatal("threshold checks must allow absent samples and reject measured utilization at the ceiling")
	}
}
