package backend

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

var roomDirectoryLatencyBounds = [...]time.Duration{
	100 * time.Microsecond, 250 * time.Microsecond, 500 * time.Microsecond,
	time.Millisecond, 2 * time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond, 25 * time.Millisecond,
	50 * time.Millisecond, 100 * time.Millisecond, 250 * time.Millisecond, 500 * time.Millisecond,
	time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second,
}

var roomCandidateProbeBounds = [...]int{0, 1, 2, 4, 8, 16, 32, 64}

type roomDirectoryPhase string

const (
	candidateQueryPhase     roomDirectoryPhase = "candidate_query"
	localCandidatePhase     roomDirectoryPhase = "local_candidate"
	remoteCandidatePhase    roomDirectoryPhase = "remote_candidate"
	heldSeatLookupPhase     roomDirectoryPhase = "held_seat_lookup"
	hostPlacementQueryPhase roomDirectoryPhase = "host_placement_query"
	seatClaimPhase          roomDirectoryPhase = "seat_claim"
	seatTicketPhase         roomDirectoryPhase = "seat_ticket"
	seatIssuePhase          roomDirectoryPhase = "seat_issue"
	lobbyReadPhase          roomDirectoryPhase = "lobby_read"
	lobbyProjectionPhase    roomDirectoryPhase = "lobby_projection"
	lobbyRefreshPhase       roomDirectoryPhase = "lobby_refresh"
)

type roomDirectoryOutcome string

const (
	directoryChanged   roomDirectoryOutcome = "changed"
	directoryUnchanged roomDirectoryOutcome = "unchanged"
	directorySkipped   roomDirectoryOutcome = "skipped"
)

const (
	roomPhaseMetric = "astra_room_directory_phase_duration_seconds"
	roomJoinMetric  = "astra_room_directory_join_duration_seconds"
	roomProbeMetric = "astra_room_directory_candidate_probes"
)

type roomDirectoryMetricKey struct {
	name, label, value string
	outcome            roomDirectoryOutcome
}

type roomCandidateProbeSample struct {
	bins       [len(roomCandidateProbeBounds)]uint64
	count, sum uint64
}

// All series use dimensions set inside the platform. A filter, host address,
// room ID or error string never becomes a metric label.
type roomDirectoryMetrics struct {
	mu        sync.RWMutex
	durations map[roomDirectoryMetricKey]*ApplicationDurationHistogram
	probes    roomCandidateProbeSample
}

func classifyRoomDirectoryOutcome(err error) roomDirectoryOutcome {
	var networkTimeout interface{ Timeout() bool }
	switch {
	case err == nil:
		return "ok"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &networkTimeout) && networkTimeout.Timeout():
		return "timeout"
	case errors.Is(err, errIncompatibleRoomCandidate):
		return "incompatible"
	case errors.Is(err, ErrNotFound):
		return "miss"
	case errors.Is(err, ErrInvalid), errors.Is(err, ErrUnauthorized), errors.Is(err, ErrForbidden), errors.Is(err, ErrConflict),
		errors.Is(err, netcode.ErrInvalidAdmission), errors.Is(err, netcode.ErrRoomFull), errors.Is(err, netcode.ErrRoomLocked),
		errors.Is(err, netcode.ErrRoomBusy), errors.Is(err, netcode.ErrRoomClosed), errors.Is(err, netcode.ErrIdentityInUse),
		errors.Is(err, admission.ErrPaused):
		return "rejected"
	default:
		return "error"
	}
}

func (m *roomDirectoryMetrics) observePhase(phase roomDirectoryPhase, started time.Time, err error) {
	m.observePhaseOutcome(phase, started, classifyRoomDirectoryOutcome(err))
}

func (m *roomDirectoryMetrics) observePhaseOutcome(phase roomDirectoryPhase, started time.Time, outcome roomDirectoryOutcome) {
	m.observeDuration(roomDirectoryMetricKey{roomPhaseMetric, "phase", string(phase), outcome}, time.Since(started))
}

func (m *roomDirectoryMetrics) observeJoin(create bool, started time.Time, err error) {
	operation := "join"
	if create {
		operation = "join_or_create"
	}
	m.observeDuration(roomDirectoryMetricKey{roomJoinMetric, "operation", operation, classifyRoomDirectoryOutcome(err)}, time.Since(started))
}

func (m *roomDirectoryMetrics) observeDuration(key roomDirectoryMetricKey, elapsed time.Duration) {
	m.mu.RLock()
	histogram := m.durations[key]
	m.mu.RUnlock()
	if histogram == nil {
		m.mu.Lock()
		if m.durations == nil {
			m.durations = make(map[roomDirectoryMetricKey]*ApplicationDurationHistogram)
		}
		histogram = m.durations[key]
		if histogram == nil {
			histogram = &ApplicationDurationHistogram{bounds: roomDirectoryLatencyBounds[:], bins: make([]uint64, len(roomDirectoryLatencyBounds))}
			m.durations[key] = histogram
		}
		m.mu.Unlock()
	}
	histogram.Observe(elapsed)
}

func (m *roomDirectoryMetrics) observeProbes(count int) {
	bucket, _ := slices.BinarySearch(roomCandidateProbeBounds[:], count)
	m.mu.Lock()
	defer m.mu.Unlock()
	if bucket < len(m.probes.bins) {
		m.probes.bins[bucket]++
	}
	m.probes.count++
	m.probes.sum += uint64(count)
}

func (m *roomDirectoryMetrics) write(w io.Writer) {
	m.mu.RLock()
	durations, probes := maps.Clone(m.durations), m.probes
	m.mu.RUnlock()
	keys := slices.SortedFunc(maps.Keys(durations), func(left, right roomDirectoryMetricKey) int {
		return cmp.Or(cmp.Compare(left.name, right.name), cmp.Compare(left.value, right.value), cmp.Compare(left.outcome, right.outcome))
	})
	var lastFamily string
	for _, key := range keys {
		if key.name != lastFamily {
			fmt.Fprintf(w, "# TYPE %s histogram\n", key.name)
			lastFamily = key.name
		}
		labels := fmt.Sprintf("{%s=%q,outcome=%q}", key.label, key.value, key.outcome)
		durations[key].writePrometheus(w, key.name, labels)
	}
	fmt.Fprintf(w, "# TYPE %s histogram\n", roomProbeMetric)
	var cumulative uint64
	for index, upper := range roomCandidateProbeBounds {
		cumulative += probes.bins[index]
		fmt.Fprintf(w, "%s_bucket{le=\"%d\"} %d\n", roomProbeMetric, upper, cumulative)
	}
	fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n%s_sum %d\n%s_count %d\n",
		roomProbeMetric, probes.count, roomProbeMetric, probes.sum, roomProbeMetric, probes.count)
}
