package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func createConfirmationParty(t *testing.T, ctx context.Context, store *Store, entry, worker *httptest.Server) (Session, Session, string) {
	t.Helper()
	leader, leaderCharacter := roomTestPlayer(t, ctx, store)
	member, memberCharacter := roomTestPlayer(t, ctx, store)
	party, err := store.CreatePartyWithSettings(ctx, leader.ID, 2, PartySettings{JoinPolicy: PartyOpen})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/parties/" + party.ID
	roomTestRequest(t, ctx, worker, http.MethodPost, path+"/join", member.AccessToken, "", http.StatusOK, nil)
	for _, fixture := range []struct {
		player    Session
		character Character
		host      *httptest.Server
	}{{leader, leaderCharacter, entry}, {member, memberCharacter, worker}} {
		roomTestRequest(t, ctx, fixture.host, http.MethodPost, "/v1/presence", fixture.player.AccessToken, "", http.StatusNoContent, nil)
		roomTestRequest(t, ctx, fixture.host, http.MethodPatch, path+"/members/me", fixture.player.AccessToken,
			`{"ready":true,"character_id":"`+fixture.character.ID+`"}`, http.StatusNoContent, nil)
	}
	return leader, member, party.ID
}

func TestPostgresMatchConfirmationNeverAllocatesAnExpiredPartialBatch(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "confirm-expiring"
	rule := useMatchPolicy(mode, MatchPolicy{ConfirmationTimeout: 30 * time.Second})
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, rule)
	first, firstCharacter := roomTestPlayer(t, ctx, store)
	last, lastCharacter := roomTestPlayer(t, ctx, store)
	a := submitMatchPolicy(t, ctx, entry, first, matchmaking.Request{Mode: mode, CharacterID: firstCharacter.ID})
	b := submitMatchPolicy(t, ctx, worker, last, matchmaking.Request{Mode: mode, CharacterID: lastCharacter.ID})
	if b.Confirmation == nil {
		t.Fatal("proposal missing")
	}
	confirmMatch(t, ctx, entry, first, a.ID, b.Confirmation.ID, true, http.StatusOK)
	matcher := worker.Config.Handler.(*API).matcher
	if err := matcher.coordinate(ctx, 1, func() error {
		// Simulate the entry point stopping immediately after the last vote
		// committed, and time passing before another host loads its batch.
		ticket, _, err := matcher.queue().TicketFor(ctx, last.ID)
		if err != nil {
			return err
		}
		if ticket == nil {
			return ErrNotFound
		}
		ready, err := matcher.queue().AgreeConfirmation(ctx, last.ID, ticket, nil)
		if err != nil {
			return err
		}
		if !ready {
			return errors.New("last vote left the batch unconfirmed")
		}
		if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET expires_at = statement_timestamp() - INTERVAL '1 second' WHERE id = $1`, a.ID); err != nil {
			return err
		}
		group, err := matcher.queue().Candidates(ctx, mode, b.Confirmation.ID)
		if err != nil {
			return err
		}
		if len(group) != 2 {
			return fmt.Errorf("load the whole batch: got %d tickets, want 2", len(group))
		}
		if err := matcher.assign(ctx, group, 2); !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("expected atomic failure of expired batch, got %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	status := matchConfirmationStatus(t, ctx, entry, last)
	if status.State != "failed" || status.Grant != nil {
		t.Fatalf("an incomplete batch allocated after a ticket expired: %+v", status)
	}
	var rooms int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&rooms); err != nil || rooms != 0 {
		t.Fatalf("an expired batch created a room: %d %v", rooms, err)
	}
}

func matchConfirmationPath(ticket, confirmation string) string {
	return "/v1/matchmaking/tickets/" + ticket + "/confirmations/" + confirmation
}

func matchConfirmationStatus(t *testing.T, ctx context.Context, host *httptest.Server, player Session) matchmaking.Status {
	t.Helper()
	var status matchmaking.Status
	roomTestRequest(t, ctx, host, http.MethodGet, "/v1/matchmaking/current", player.AccessToken, "", http.StatusOK, &status)
	return status
}

func confirmMatch(t *testing.T, ctx context.Context, host *httptest.Server, player Session, ticket, batch string, accept bool, code int) matchmaking.Status {
	t.Helper()
	var status matchmaking.Status
	roomTestRequest(t, ctx, host, http.MethodPost, matchConfirmationPath(ticket, batch), player.AccessToken,
		fmt.Sprintf(`{"accept":%t}`, accept), code, &status)
	return status
}

func TestPostgresMatchConfirmationAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "confirm-seats"
	var plans atomic.Int32
	rule := useMatchPolicy(mode, MatchPolicy{ConfirmationTimeout: 30 * time.Second,
		OnGroupReady: func(context.Context, MatchBatchView) (matchmaking.RoomPlan, error) {
			plans.Add(1)
			return matchmaking.RoomPlan{RoomName: "Confirmed arena"}, nil
		},
	})
	rule.Options.Config.MaxPlayers = 3
	firstRooms, workerRooms, entry, worker := roomTestHostsWithWorker(t, ctx, store, rule)
	go func() { _ = firstRooms.network.Run(ctx) }()
	leader, member, party := createConfirmationParty(t, ctx, store, entry, worker)
	solo, character := roomTestPlayer(t, ctx, store)
	outsider := roomTestSession(t, ctx, store, Player, "game")
	labels := map[string]string{"phase": rand.Text()}
	queued := submitMatchPolicy(t, ctx, entry, leader, matchmaking.Request{Mode: mode, PartyID: party, Labels: labels})
	offered := submitMatchPolicy(t, ctx, worker, solo, matchmaking.Request{Mode: mode, CharacterID: character.ID, Labels: labels})
	if queued.State != "queued" || offered.State != "confirming" || offered.Grant != nil ||
		offered.Confirmation == nil || offered.Confirmation.Players != 3 || offered.Confirmation.Accepted != 0 ||
		!offered.Confirmation.Deadline.Before(offered.ExpiresAt) || plans.Load() != 0 {
		t.Fatalf("unexpected initial proposal: %+v", offered)
	}
	batch := offered.Confirmation.ID
	if peers := matchConfirmationStatus(t, ctx, worker, member); peers.ID != queued.ID ||
		peers.Players != 2 || peers.Confirmation == nil || peers.Confirmation.ID != batch || peers.Confirmation.Confirmed {
		t.Fatalf("whole party did not receive the same confirmation: %+v", peers)
	}
	confirmMatch(t, ctx, worker, outsider, queued.ID, batch, true, http.StatusNotFound)
	confirmMatch(t, ctx, worker, member, queued.ID, rand.Text(), true, http.StatusNotFound)
	roomTestRequest(t, ctx, entry, http.MethodPost, matchConfirmationPath(queued.ID, batch), leader.AccessToken,
		`{}`, http.StatusBadRequest, nil)
	topics := map[string]uint64{matchmaking.Topic(leader.ID): 0, matchmaking.Topic(member.ID): 0, matchmaking.Topic(solo.ID): 0}
	if err := store.liveVersions(ctx, topics); err != nil {
		t.Fatal(err)
	}
	for _, host := range []*httptest.Server{worker, entry} {
		if receipt := confirmMatch(t, ctx, host, leader, queued.ID, batch, true, http.StatusOK); receipt.Confirmation == nil ||
			!receipt.Confirmation.Confirmed || receipt.Confirmation.Accepted != 1 || receipt.Grant != nil ||
			!receipt.Confirmation.Deadline.Equal(offered.Confirmation.Deadline) {
			t.Fatalf("duplicate acceptance changed progress: %+v", receipt)
		}
	}
	after := map[string]uint64{matchmaking.Topic(leader.ID): 0, matchmaking.Topic(member.ID): 0, matchmaking.Topic(solo.ID): 0}
	if err := store.liveVersions(ctx, after); err != nil {
		t.Fatal(err)
	}
	for topic, before := range topics {
		if after[topic] != before+1 {
			t.Fatalf("acceptance failed to notify a group member once: %s (%d -> %d)", topic, before, after[topic])
		}
	}
	if status := matchConfirmationStatus(t, ctx, worker, member); status.Confirmation == nil ||
		status.Confirmation.Confirmed || status.Confirmation.Accepted != 1 {
		t.Fatalf("party leader confirmed on behalf of another account: %+v", status)
	}
	var rooms int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&rooms); err != nil ||
		rooms != 0 || plans.Load() != 0 {
		t.Fatalf("confirmation allocated a room or ran the planner before all members agreed: %d %v", rooms, err)
	}

	start, outcomes := make(chan struct{}), make(chan error, 2)
	for _, fixture := range []struct {
		host   *httptest.Server
		player Session
		ticket string
	}{{entry, member, queued.ID}, {worker, solo, offered.ID}} {
		go func() {
			<-start
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, fixture.host.URL+matchConfirmationPath(fixture.ticket, batch),
				strings.NewReader(`{"accept":true}`))
			if err == nil {
				req.Header.Set("Authorization", "Bearer "+fixture.player.AccessToken)
				if resp, requestErr := fixture.host.Client().Do(req); requestErr != nil {
					err = requestErr
				} else {
					if resp.StatusCode != http.StatusOK {
						err = fmt.Errorf("confirmation returned status %d", resp.StatusCode)
					}
					_ = resp.Body.Close()
				}
			}
			outcomes <- err
		}()
	}
	close(start)
	for range 2 {
		if err := <-outcomes; err != nil {
			t.Fatal(err)
		}
	}
	roomID, grants := "", map[string]bool{}
	for _, user := range []Session{solo, leader, member} {
		status := matchConfirmationStatus(t, ctx, worker, user)
		if status.State != "matched" || status.Confirmation != nil || status.Grant == nil ||
			status.Grant.Room.Name != "Confirmed arena" || grants[status.Grant.Ticket] ||
			roomID != "" && roomID != status.Grant.Room.ID {
			t.Fatalf("the confirmed group did not receive distinct grants to one room: %+v", status)
		}
		roomID = status.Grant.Room.ID
		grants[status.Grant.Ticket] = true
	}
	repeat := confirmMatch(t, ctx, entry, solo, offered.ID, batch, true, http.StatusOK)
	if repeat.Grant == nil || !grants[repeat.Grant.Ticket] || plans.Load() != 1 {
		t.Fatalf("replaying a committed confirmation reassigned the group: %+v", repeat)
	}
	var seats int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_seats WHERE room_id = $1`, roomID).Scan(&seats); err != nil || seats != 3 {
		t.Fatalf("confirmed group did not reserve three seats: %d %v", seats, err)
	}
	direct, directCharacter := roomTestPlayer(t, ctx, store)
	existing, err := workerRooms.create(ctx, direct.ID, roomdirectory.CreateRoom{Name: "Direct reservation", Mode: mode}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	explicit := submitMatchPolicy(t, ctx, entry, direct, matchmaking.Request{Mode: mode, CharacterID: directCharacter.ID, RoomID: existing.ID})
	if explicit.State != "matched" || explicit.Confirmation != nil || explicit.Grant == nil ||
		explicit.Grant.Room.ID != existing.ID || plans.Load() != 1 {
		t.Fatalf("confirmations changed explicit room reservations: %+v", explicit)
	}
}

func TestPostgresMatchConfirmationDeclineAndExpiry(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const mode = "confirm-expiry"
	rule := useMatchPolicy(mode, MatchPolicy{ConfirmationTimeout: 30 * time.Second})
	rule.Options.Config.MaxPlayers = 3
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, rule)
	leader, member, party := createConfirmationParty(t, ctx, store, entry, worker)
	solo, character := roomTestPlayer(t, ctx, store)
	labels := map[string]string{"phase": rand.Text()}
	partyRequest, soloRequest := matchmaking.Request{Mode: mode, PartyID: party, Labels: labels}, matchmaking.Request{Mode: mode, CharacterID: character.ID, Labels: labels}
	original := submitMatchPolicy(t, ctx, entry, solo, soloRequest)
	expectRequeued := func() {
		t.Helper()
		ticket := loadMatchPolicyTicket(t, ctx, worker, solo)
		if ticket.ID != original.ID || ticket.State != "queued" || ticket.Batch != "" ||
			ticket.ConfirmUntil.Valid || ticket.Confirmation.Confirmed || !ticket.Expires.Equal(original.ExpiresAt) {
			t.Fatalf("the eligible peer's original ticket was changed: %+v", ticket)
		}
	}
	first := submitMatchPolicy(t, ctx, worker, leader, partyRequest)
	if first.Confirmation == nil {
		t.Fatal("first proposal missing")
	}
	oldBatch := first.Confirmation.ID
	confirmMatch(t, ctx, worker, solo, original.ID, oldBatch, true, http.StatusOK)
	for _, host := range []*httptest.Server{entry, worker} {
		declined := confirmMatch(t, ctx, host, member, first.ID, oldBatch, false, http.StatusOK)
		if declined.State != "failed" || declined.Failure != matchmaking.ConfirmationDeclined || declined.Grant != nil {
			t.Fatalf("decline was not durable: %+v", declined)
		}
	}
	expectRequeued()
	confirmMatch(t, ctx, worker, solo, original.ID, oldBatch, true, http.StatusNotFound)
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/matchmaking/tickets/"+first.ID, leader.AccessToken, "", http.StatusNoContent, nil)

	second := submitMatchPolicy(t, ctx, entry, leader, partyRequest)
	if second.ID == first.ID || second.Confirmation == nil || second.Confirmation.ID == oldBatch || second.Confirmation.Accepted != 0 {
		t.Fatalf("new proposal reused a declined vote or batch: %+v", second)
	}
	batch := second.Confirmation.ID
	confirmMatch(t, ctx, entry, solo, original.ID, batch, true, http.StatusOK)
	confirmMatch(t, ctx, worker, leader, second.ID, batch, true, http.StatusOK)
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET confirm_until = statement_timestamp() - INTERVAL '1 second'
		WHERE batch_id = $1 AND match_state = 'confirming'`, batch); err != nil {
		t.Fatal(err)
	}
	workerMatcher := worker.Config.Handler.(*API).matcher
	if err := workerMatcher.coordinate(ctx, 1, func() error { return workerMatcher.queue().Prune(ctx) }); err != nil {
		t.Fatal(err)
	}
	for _, account := range []Session{leader, member} {
		status := matchConfirmationStatus(t, ctx, entry, account)
		if status.State != "failed" || status.Failure != matchmaking.ConfirmationTimeout || status.Grant != nil {
			t.Fatalf("timeout split the original party: %+v", status)
		}
	}
	confirmMatch(t, ctx, entry, member, second.ID, batch, true, http.StatusGone)
	expectRequeued()
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/matchmaking/tickets/"+second.ID, leader.AccessToken, "", http.StatusNoContent, nil)

	third := submitMatchPolicy(t, ctx, worker, leader, partyRequest)
	if third.Confirmation == nil {
		t.Fatal("subsequent proposal missing")
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/matchmaking/tickets/"+third.ID, member.AccessToken, "", http.StatusNoContent, nil)
	expectRequeued()
	confirmMatch(t, ctx, worker, leader, third.ID, third.Confirmation.ID, true, http.StatusNotFound)

	fourth := submitMatchPolicy(t, ctx, worker, leader, partyRequest)
	if fourth.Confirmation == nil {
		t.Fatal("deadline cancellation proposal missing")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE match_tickets SET confirm_until = statement_timestamp() - INTERVAL '1 second'
		WHERE batch_id = $1 AND match_state = 'confirming'`, fourth.Confirmation.ID); err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/matchmaking/tickets/"+fourth.ID, leader.AccessToken, "", http.StatusNoContent, nil)
	status := matchConfirmationStatus(t, ctx, worker, solo)
	if status.State != "failed" || status.Failure != matchmaking.ConfirmationTimeout {
		t.Fatalf("late cancellation bypassed the deadline for the other unconfirmed ticket: %+v", status)
	}
	var rooms int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM hosted_rooms WHERE mode_key = $1`, mode).Scan(&rooms); err != nil || rooms != 0 {
		t.Fatalf("cancelled confirmation created a room: %d %v", rooms, err)
	}
}
