package backend

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestRoomDirectoryMetricsSeparatePhasesAndCountProbes(t *testing.T) {
	var metrics roomDirectoryMetrics
	metrics.observeDuration(roomDirectoryMetricKey{roomPhaseMetric, "phase", string(seatClaimPhase), "ok"}, time.Millisecond)
	metrics.observePhase(remoteCandidatePhase, time.Now(), errIncompatibleRoomCandidate)
	metrics.observePhase(remoteCandidatePhase, time.Now(), errors.New("an internal per-character error"))
	metrics.observePhase(heldSeatLookupPhase, time.Now(), ErrNotFound)
	metrics.observePhase(seatTicketPhase, time.Now(), netcode.ErrRoomFull)
	metrics.observePhaseOutcome(lobbyProjectionPhase, time.Now(), directoryChanged)
	metrics.observePhaseOutcome(lobbyProjectionPhase, time.Now(), directoryUnchanged)
	metrics.observeJoin(true, time.Now(), errors.Join(errors.New("another internal error"), context.DeadlineExceeded))
	metrics.observeJoin(false, time.Now(), nil)
	for _, probes := range []int{0, 1, 3, 100} {
		metrics.observeProbes(probes)
	}
	var out strings.Builder
	metrics.write(&out)
	output := out.String()
	for _, line := range []string{
		`astra_room_directory_phase_duration_seconds_bucket{phase="seat_claim",outcome="ok",le="0.0005"} 0`,
		`astra_room_directory_phase_duration_seconds_bucket{phase="seat_claim",outcome="ok",le="0.001"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="remote_candidate",outcome="incompatible"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="remote_candidate",outcome="error"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="held_seat_lookup",outcome="miss"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="seat_ticket",outcome="rejected"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="lobby_projection",outcome="changed"} 1`,
		`astra_room_directory_phase_duration_seconds_count{phase="lobby_projection",outcome="unchanged"} 1`,
		`astra_room_directory_join_duration_seconds_count{operation="join_or_create",outcome="timeout"} 1`,
		`astra_room_directory_join_duration_seconds_count{operation="join",outcome="ok"} 1`,
		`astra_room_directory_candidate_probes_bucket{le="0"} 1`,
		`astra_room_directory_candidate_probes_bucket{le="1"} 2`,
		`astra_room_directory_candidate_probes_bucket{le="4"} 3`,
		`astra_room_directory_candidate_probes_bucket{le="+Inf"} 4`,
		`astra_room_directory_candidate_probes_sum 104`,
	} {
		if !strings.Contains(output, "\n"+line+"\n") {
			t.Errorf("missing sample %s", line)
		}
	}
	if strings.Contains(output, "internal per-character error") || strings.Contains(output, "another internal error") {
		t.Fatal("dynamic errors leaked into metric labels")
	}
}
