package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresMatchQueueStatsAreScopedAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	mode := useMatchPolicy("queue-stats-"+rand.Text(), MatchPolicy{ConfirmationTimeout: 20 * time.Second})
	entryRooms, workerRooms, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = FALSE WHERE id = $1`, entryRooms.node.ID); err != nil {
		t.Fatal(err)
	}
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	anchor, anchorCharacter := roomTestPlayer(t, ctx, store)
	peer, peerCharacter := roomTestPlayer(t, ctx, store)
	spare, spareCharacter := roomTestPlayer(t, ctx, store)
	const playerPath = "/v1/matchmaking/queues"
	const operatorPath = "/v1/admin/matchmaking/queues"
	workerQueue := operatorPath + "?node=" + workerRooms.node.ID
	roomTestRequest(t, ctx, entry, http.MethodGet, playerPath, "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, operatorPath, anchor.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, playerPath, operator.AccessToken, "", http.StatusForbidden, nil)
	readOperator := func(path string) (matchQueueReport, matchQueueView) {
		t.Helper()
		var report matchQueueReport
		roomTestRequest(t, ctx, entry, http.MethodGet, path, operator.AccessToken, "", http.StatusOK, &report)
		for _, queue := range report.Queues {
			if queue.Mode == mode.Key {
				return report, queue
			}
		}
		t.Fatalf("mode not reported: %+v", report)
		return matchQueueReport{}, matchQueueView{}
	}
	request := func(character Character, phase string) matchmaking.Request {
		return matchmaking.Request{Mode: mode.Key, CharacterID: character.ID, Labels: map[string]string{"phase": phase}}
	}
	queued := submitMatchPolicy(t, ctx, entry, anchor, request(anchorCharacter, "co-op"))
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET created_at = statement_timestamp() - INTERVAL '3 seconds' WHERE id = $1`, queued.ID); err != nil {
		t.Fatal(err)
	}
	// The operator sees the same live queue from either host, and the player's
	// summary exposes no per-ticket data, names, or cancellation timings.
	for _, path := range []string{operatorPath, workerQueue} {
		report, queue := readOperator(path)
		if report.WindowSeconds != 300 || queue.QueuedGroups != 1 || queue.InFlightGroups != 0 ||
			queue.OldestQueueSeconds == nil || *queue.OldestQueueSeconds < 3 || queue.MatchWait.Samples != 0 {
			t.Fatalf("unexpected queued summary from %s: %+v", path, queue)
		}
	}
	readPlayer := func(host *httptest.Server) matchQueueOccupancyView {
		t.Helper()
		var raw json.RawMessage
		roomTestRequest(t, ctx, host, http.MethodGet, playerPath, anchor.AccessToken, "", http.StatusOK, &raw)
		for _, private := range []string{queued.ID, anchor.ID, "co-op", "match_wait", "cancel_latency"} {
			if strings.Contains(string(raw), private) {
				t.Fatalf("player summary exposes %q: %s", private, raw)
			}
		}
		var summary matchQueueOccupancyView
		if err := json.Unmarshal(raw, &summary); err != nil {
			t.Fatal(err)
		}
		return summary
	}
	players := readPlayer(worker)
	i := slices.IndexFunc(players.Queues, func(queue matchmaking.QueueOccupancy) bool { return queue.Mode == mode.Key })
	if players.SampledAt.IsZero() || i < 0 || players.Queues[i].QueuedGroups != 1 {
		t.Fatalf("player could not see the queued group: %+v", players)
	}
	if second := readPlayer(worker); !second.SampledAt.Equal(players.SampledAt) {
		t.Fatalf("consecutive reads did not reuse the bounded sample: %+v / %+v", players, second)
	}
	match := submitMatchPolicy(t, ctx, worker, peer, request(peerCharacter, "co-op"))
	if match.Confirmation == nil {
		t.Fatalf("ready tickets did not enter confirmation: %+v", match)
	}
	_, pending := readOperator(workerQueue)
	if pending.QueuedGroups != 0 || pending.InFlightGroups != 2 || pending.MatchWait.Samples != 0 || pending.OldestQueueSeconds != nil {
		t.Fatalf("uncommitted placement counted as a match: %+v", pending)
	}
	confirmMatch(t, ctx, worker, anchor, queued.ID, match.Confirmation.ID, true, http.StatusOK)
	confirmMatch(t, ctx, entry, peer, match.ID, match.Confirmation.ID, true, http.StatusOK)
	if result := matchConfirmationStatus(t, ctx, worker, anchor); result.State != "matched" || result.Grant == nil {
		t.Fatalf("test group was never assigned: %+v", result)
	}
	if _, write := readOperator(operatorPath); write.MatchWait.Samples != 2 || write.MatchWait.P99Seconds == nil || *write.MatchWait.P99Seconds < 3 {
		t.Fatalf("completion did not count each group's wait at the deciding node: %+v", write.MatchWait)
	}
	if _, remote := readOperator(workerQueue); remote.MatchWait.Samples != 0 {
		t.Fatalf("latency sample was duplicated on another host: %+v", remote.MatchWait)
	}
	left := submitMatchPolicy(t, ctx, entry, spare, request(spareCharacter, "cancel"))
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/matchmaking/tickets/"+left.ID, spare.AccessToken, "", http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/matchmaking/tickets/"+left.ID, spare.AccessToken, "", http.StatusNotFound, nil)
	if _, remote := readOperator(workerQueue); remote.CancelLatency.Samples != 1 || remote.QueuedGroups != 0 || remote.CancelLatency.P99Seconds == nil {
		t.Fatalf("cancellation sample was missing or counted the stale retry: %+v", remote)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, entry.URL+"/metrics?node="+workerRooms.node.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+operator.AccessToken)
	response, err := entry.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	metrics, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || !strings.HasPrefix(response.Header.Get("Content-Type"), "text/plain") ||
		!strings.Contains(string(metrics), `astra_matchmaking_cancel_latency_seconds_count{mode="`+mode.Key+`"} 1`+"\n") ||
		!strings.Contains(string(metrics), `astra_matchmaking_wait_seconds_count{mode="`+mode.Key+`"} 0`+"\n") {
		t.Fatalf("missing queue metrics from remote node: status %d, error %v", response.StatusCode, err)
	}
}
