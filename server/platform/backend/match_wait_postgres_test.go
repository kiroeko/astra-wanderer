package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresMatchWaitStagesAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	const capacity = 4
	mode := useMatchPolicy("wait-"+rand.Text(), MatchPolicy{
		ConfirmationTimeout: 30 * time.Second,
		WaitStages: []MatchWaitStage{
			{PreferredPlayers: capacity, MaxLevelGap: new(0)},
			{AfterSeconds: 60, PreferredPlayers: 2, MaxLevelGap: new(2)},
			{AfterSeconds: 120, MaxLevelGap: new(3)},
		},
	})
	mode.Options.Config.MaxPlayers = capacity
	mode.NumericProperties = []string{"rating"}
	mode.MatchLevel = func(character Character) int {
		var save struct{ Level int }
		if err := json.Unmarshal(character.Save.Data, &save); err != nil {
			return 0
		}
		return save.Level
	}
	entryRooms, workerRooms, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET accepts_rooms = FALSE WHERE id = $1`, entryRooms.node.ID); err != nil {
		t.Fatal(err)
	}
	type entryTicket struct {
		player Session
		id     string
	}
	phase := rand.Text()
	submit := func(host *httptest.Server, level int, rating, low, high float64, change func(*matchmaking.Request)) entryTicket {
		t.Helper()
		player := roomTestSession(t, ctx, store, Player, "game")
		character, err := store.CreateCharacter(ctx, player.ID, "Search fixture", "fixture",
			json.RawMessage(fmt.Sprintf(`{"level": %d}`, level)))
		if err != nil {
			t.Fatal(err)
		}
		request := matchmaking.Request{Mode: mode.Key, CharacterID: character.ID, Region: "east", MinPlayers: 2,
			Labels: map[string]string{"phase": phase}, NumericProperties: matchmaking.NumericProperties{"rating": rating},
			NumericFilters:   map[string]matchmaking.NumericRange{"rating": {Min: &low, Max: &high}},
			StringProperties: map[string]string{"build": "release"}, StringFilters: map[string][]string{"build": {"release"}}}
		if change != nil {
			change(&request)
		}
		status := submitMatchPolicy(t, ctx, host, player, request)
		if status.State != "queued" || status.ID == "" || status.Confirmation != nil {
			t.Fatalf("ticket matched before its first stage permitted it: %+v", status)
		}
		return entryTicket{player, status.ID}
	}
	anchor := submit(entry, 10, 50, 45, 55, func(r *matchmaking.Request) { r.MaxLevelGap = 3 })
	peer := submit(worker, 13, 55, 50, 50, nil)
	fresh := submit(worker, 10, 54, 50, 50, nil)
	strictSeats := submit(worker, 10, 51, 50, 50, func(r *matchmaking.Request) { r.MinPlayers = capacity })
	strictLevel := submit(entry, 13, 52, 50, 50, func(r *matchmaking.Request) { r.MaxLevelGap = 1 })
	reverseFilter := submit(worker, 10, 50, 70, 70, nil)
	blocked := []entryTicket{strictSeats, strictLevel, reverseFilter,
		submit(entry, 10, 56, 50, 50, nil),
		submit(worker, 10, 51, 50, 50, func(r *matchmaking.Request) { r.StringProperties["build"] = "canary" }),
		submit(entry, 10, 51, 50, 50, func(r *matchmaking.Request) { r.Region = "west" }),
		submit(worker, 10, 51, 50, 50, func(r *matchmaking.Request) { r.Labels["phase"] = "other" }),
	}

	age := func(ticket entryTicket, seconds int) {
		t.Helper()
		result, err := store.db.ExecContext(ctx, `UPDATE match_tickets
			SET created_at = statement_timestamp() - $2::integer * INTERVAL '1 second' WHERE id = $1`, ticket.id, seconds)
		if err != nil {
			t.Fatal(err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed != 1 {
			t.Fatalf("age changed %d tickets: %v", changed, err)
		}
	}
	sweep := func(host *httptest.Server) {
		t.Helper()
		if err := host.Config.Handler.(*API).matcher.Tick(ctx); err != nil {
			t.Fatal(err)
		}
	}
	assertQueued := func(ticket entryTicket, reason string) {
		t.Helper()
		status := matchConfirmationStatus(t, ctx, entry, ticket.player)
		if status.ID != ticket.id || status.State != "queued" || status.Confirmation != nil || status.Grant != nil {
			t.Fatalf("%s: %+v", reason, status)
		}
	}
	age(anchor, 70)
	for _, ticket := range blocked {
		age(ticket, 130)
	}
	sweep(worker)
	assertQueued(anchor, "a fresh same-level peer still wants four seats")
	assertQueued(fresh, "an older anchor relaxed the fresh ticket's seats")

	age(peer, 70)
	sweep(entry)
	assertQueued(anchor, "the second stage still limits both tickets to a gap of two")
	assertQueued(peer, "the second stage allowed a level gap of three")

	age(anchor, 130)
	sweep(worker)
	assertQueued(anchor, "the anchor's wider level gap does not apply to its peer")
	assertQueued(peer, "the peer's own stage was not applied")

	age(peer, 130)
	sweep(worker)
	left := matchConfirmationStatus(t, ctx, entry, anchor.player)
	right := matchConfirmationStatus(t, ctx, worker, peer.player)
	if left.ID != anchor.id || right.ID != peer.id || left.State != "confirming" || right.State != "confirming" ||
		left.Confirmation == nil || right.Confirmation == nil || left.Confirmation.ID == "" ||
		left.Confirmation.ID != right.Confirmation.ID || left.Confirmation.Players != 2 || right.Confirmation.Players != 2 ||
		left.Grant != nil || right.Grant != nil {
		t.Fatalf("inclusive numeric bound and staged widening did not select the expected tickets: %+v / %+v", left, right)
	}
	for _, ticket := range blocked {
		assertQueued(ticket, "wait stages changed a hard criterion")
	}
	assertQueued(fresh, "a fresh candidate must still wait for a full room")

	batch := left.Confirmation.ID
	if accepted := confirmMatch(t, ctx, worker, anchor.player, anchor.id, batch, true, http.StatusOK); accepted.Confirmation == nil ||
		accepted.Confirmation.Accepted != 1 || accepted.Grant != nil {
		t.Fatalf("the first vote changed the normal confirmation flow: %+v", accepted)
	}
	confirmMatch(t, ctx, entry, peer.player, peer.id, batch, true, http.StatusOK)
	left = matchConfirmationStatus(t, ctx, worker, anchor.player)
	right = matchConfirmationStatus(t, ctx, entry, peer.player)
	if left.ID != anchor.id || right.ID != peer.id || left.State != "matched" || right.State != "matched" ||
		left.Grant == nil || right.Grant == nil || left.Grant.Ticket == right.Grant.Ticket ||
		left.Grant.Room.ID != right.Grant.Room.ID || left.Grant.Room.Node.ID != workerRooms.node.ID {
		t.Fatalf("confirmations did not allocate the original pair on the room worker: %+v / %+v", left, right)
	}
	var seats int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_seats WHERE room_id = $1`, left.Grant.Room.ID).Scan(&seats); err != nil || seats != 2 {
		t.Fatalf("confirmed partial room should reserve two seats: %d %v", seats, err)
	}
}
