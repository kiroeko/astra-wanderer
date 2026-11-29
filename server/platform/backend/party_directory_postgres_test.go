package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresPartyDirectoryAndAdmissionAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	leader, leaderCharacter := roomTestPlayer(t, ctx, store)
	first, firstCharacter := roomTestPlayer(t, ctx, store)
	second, secondCharacter := roomTestPlayer(t, ctx, store)
	otherLeader := roomTestSession(t, ctx, store, Player, "game")
	openLeader := roomTestSession(t, ctx, store, Player, "game")
	label := rand.Text()
	request := func(server *httptest.Server, method, path string, user Session, in, out any, want int) {
		t.Helper()
		var body string
		if in != nil {
			data, err := json.Marshal(in)
			if err != nil {
				t.Fatal(err)
			}
			body = string(data)
		}
		roomTestRequest(t, ctx, server, method, path, user.AccessToken, body, want, out)
	}
	create := func(owner Session, settings PartySettings) Party {
		t.Helper()
		var party Party
		request(entry, http.MethodPost, "/v1/parties", owner, struct {
			Capacity int `json:"capacity"`
			PartySettings
		}{2, settings}, &party, http.StatusCreated)
		return party
	}
	list := func(query string) PartyDirectoryPage {
		t.Helper()
		var page PartyDirectoryPage
		request(worker, http.MethodGet, "/v1/parties?label.activity="+label+query, leader, nil, &page, http.StatusOK)
		return page
	}
	hidden := create(otherLeader, PartySettings{Labels: map[string]string{"activity": label}})
	approval := create(leader, PartySettings{JoinPolicy: PartyApproval, Listed: true, Labels: map[string]string{"activity": label}})
	open := create(openLeader, PartySettings{JoinPolicy: PartyOpen, Listed: true, Labels: map[string]string{"activity": label}})
	if hidden.JoinPolicy != PartyInviteOnly || hidden.Listed {
		t.Fatalf("default invites-only party changed policy: %+v", hidden)
	}
	request(worker, http.MethodPost, "/v1/parties/"+hidden.ID+"/join", first, nil, nil, http.StatusForbidden)
	firstPage := list("&limit=1")
	if len(firstPage.Parties) != 1 || firstPage.Next == "" {
		t.Fatalf("directory did not paginate the public parties: %+v", firstPage)
	}
	secondPage := list("&limit=1&after=" + firstPage.Next)
	if len(secondPage.Parties) != 1 || secondPage.Next != "" ||
		!slices.Contains([]string{approval.ID, open.ID}, firstPage.Parties[0].ID) ||
		!slices.Contains([]string{approval.ID, open.ID}, secondPage.Parties[0].ID) ||
		firstPage.Parties[0].ID == secondPage.Parties[0].ID {
		t.Fatalf("directory leaked hidden parties or repeated a row: %+v %+v", firstPage, secondPage)
	}
	if page := list("&join_policy=approval&min_seats=1"); len(page.Parties) != 1 || page.Parties[0].ID != approval.ID {
		t.Fatalf("directory did not filter policy and capacity: %+v", page)
	}
	request(worker, http.MethodGet, "/v1/parties?limit=0", leader, nil, nil, http.StatusBadRequest)

	path := "/v1/parties/" + approval.ID
	apply := func(server *httptest.Server, applicant Session) PartyJoinRequest {
		t.Helper()
		var state PartyJoinResult
		request(server, http.MethodPost, path+"/join", applicant, nil, &state, http.StatusOK)
		if state.State != "pending" || state.Request == nil || state.Request.AccountID != applicant.ID ||
			state.Request.ExpiresAt.Sub(state.Request.CreatedAt) != 5*time.Minute {
			t.Fatalf("approval party did not create a five-minute application: %+v", state)
		}
		return *state.Request
	}
	left, right := apply(entry, first), apply(worker, second)
	if retry := apply(worker, first); retry != left {
		t.Fatalf("repeated application from another host changed its receipt: %+v vs %+v", retry, left)
	}
	var pending []PartyJoinRequest
	request(worker, http.MethodGet, path+"/join-requests", leader, nil, &pending, http.StatusOK)
	request(entry, http.MethodGet, path+"/join-requests", first, nil, nil, http.StatusForbidden)
	if len(pending) != 2 {
		t.Fatalf("leader cannot see the bounded pending list: %+v", pending)
	}
	notices, err := store.Inbox.List(ctx, leader.ID, 0, true)
	if err != nil || len(notices) != 2 || notices[0].Kind != "party_join_request" || notices[1].Kind != "party_join_request" {
		t.Fatalf("pending request did not notify the leader once per applicant: %+v %v", notices, err)
	}

	ready := func(server *httptest.Server, user Session, character Character, partyID string) {
		request(server, http.MethodPost, "/v1/presence", user, nil, nil, http.StatusNoContent)
		request(server, http.MethodPatch, "/v1/parties/"+partyID+"/members/me", user,
			map[string]any{"character_id": character.ID, "ready": true}, nil, http.StatusNoContent)
	}
	enqueueSearch := func(user Session, filter matchmaking.Request) {
		var match matchmaking.Status
		request(entry, http.MethodPost, "/v1/matchmaking", user, filter, &match, http.StatusCreated)
		if match.State != "queued" {
			t.Fatalf("fixture did not enter matchmaking: %+v", match)
		}
	}
	ready(entry, leader, leaderCharacter, approval.ID)
	matchLabels := map[string]string{"phase": label}
	enqueueSearch(leader, matchmaking.Request{Mode: "listing", PartyID: approval.ID, Labels: matchLabels})
	enqueueSearch(first, matchmaking.Request{Mode: "listing", CharacterID: firstCharacter.ID, Labels: matchLabels})
	enqueueSearch(second, matchmaking.Request{Mode: "listing", CharacterID: secondCharacter.ID, Labels: matchLabels})
	request(worker, http.MethodDelete, path+"/members/me", first, nil, nil, http.StatusForbidden)
	var stillQueued matchmaking.Status
	request(entry, http.MethodGet, "/v1/matchmaking/current", leader, nil, &stillQueued, http.StatusOK)
	if stillQueued.State != "queued" {
		t.Fatalf("non-member's leave request cancelled the party search: %+v", stillQueued)
	}

	request(entry, http.MethodPost, path+"/join-requests/"+left.ID+"/accept", second, nil, nil, http.StatusForbidden)
	type decision struct {
		application PartyJoinRequest
		status      int
		err         error
	}
	start := make(chan struct{})
	results := make(chan decision, 2)
	for _, target := range []struct {
		host *httptest.Server
		item PartyJoinRequest
	}{{entry, left}, {worker, right}} {
		go func() {
			<-start
			endpoint := target.host.URL + path + "/join-requests/" + target.item.ID + "/accept"
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
			outcome := decision{application: target.item, err: err}
			if err == nil {
				req.Header.Set("Authorization", "Bearer "+leader.AccessToken)
				resp, err := target.host.Client().Do(req)
				outcome.err = err
				if err == nil {
					outcome.status = resp.StatusCode
					_ = resp.Body.Close()
				}
			}
			results <- outcome
		}()
	}
	close(start)
	winner, loser := <-results, <-results
	if loser.status == http.StatusNoContent {
		winner, loser = loser, winner
	}
	if winner.err != nil || loser.err != nil || winner.status != http.StatusNoContent || loser.status != http.StatusConflict {
		t.Fatalf("concurrent approvals overfilled the party: %+v %+v", winner, loser)
	}
	confirmed, err := store.PartyFor(ctx, winner.application.AccountID)
	if err != nil || confirmed == nil || confirmed.ID != approval.ID || len(confirmed.Members) != 2 {
		t.Fatalf("winning applicant was not admitted: %+v %v", confirmed, err)
	}
	for _, account := range []string{leader.ID, winner.application.AccountID} {
		var ticket int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM match_ticket_members WHERE account_id = $1`, account).Scan(&ticket); err != nil || ticket != 0 {
			t.Fatalf("acceptance failed to invalidate matchmaking for %s: %d %v", account, ticket, err)
		}
	}
	if page := list("&join_policy=approval&min_seats=1"); len(page.Parties) != 0 {
		t.Fatalf("full party remained in open-seat directory: %+v", page)
	}
	request(worker, http.MethodDelete, path+"/join-requests/"+loser.application.ID, leader, nil, nil, http.StatusNoContent)
	for _, expected := range []struct {
		account, kind string
	}{{winner.application.AccountID, "party_join_accepted"}, {loser.application.AccountID, "party_join_rejected"}} {
		notifications, err := store.Inbox.List(ctx, expected.account, 0, true)
		if err != nil || len(notifications) != 1 || notifications[0].Kind != expected.kind {
			t.Fatalf("party decision was not delivered: %+v %v", notifications, err)
		}
	}
	newcomer := first
	if newcomer.ID != loser.application.AccountID {
		newcomer = second
	}
	var joined PartyJoinResult
	request(worker, http.MethodPost, "/v1/parties/"+open.ID+"/join", newcomer, nil, &joined, http.StatusOK)
	if joined.State != "joined" || joined.Party == nil || joined.Party.ID != open.ID || len(joined.Party.Members) != 2 {
		t.Fatalf("open party did not admit a player directly: %+v", joined)
	}
}

func TestPostgresPartyApprovalRevalidatesEligibility(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	leader := roomTestSession(t, ctx, store, Player, "game")
	applicant := roomTestSession(t, ctx, store, Player, "game")
	label := rand.Text()
	party, err := store.CreatePartyWithSettings(ctx, leader.ID, 2,
		PartySettings{JoinPolicy: PartyApproval, Listed: true, Labels: map[string]string{"activity": label}})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/parties/" + party.ID
	apply := func() PartyJoinRequest {
		t.Helper()
		var result PartyJoinResult
		roomTestRequest(t, ctx, entry, http.MethodPost, path+"/join", applicant.AccessToken, "", http.StatusOK, &result)
		if result.Request == nil || result.State != "pending" {
			t.Fatalf("expected pending approval: %+v", result)
		}
		return *result.Request
	}
	approve := func(item PartyJoinRequest, status int) {
		t.Helper()
		roomTestRequest(t, ctx, worker, http.MethodPost, path+"/join-requests/"+item.ID+"/accept",
			leader.AccessToken, "", status, nil)
	}
	list := func() PartyDirectoryPage {
		t.Helper()
		var page PartyDirectoryPage
		roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/parties?label.activity="+label,
			applicant.AccessToken, "", http.StatusOK, &page)
		return page
	}
	old := apply()
	if err := store.BlockAccount(ctx, applicant.ID, leader.ID); err != nil {
		t.Fatal(err)
	}
	approve(old, http.StatusForbidden)
	if page := list(); len(page.Parties) != 0 {
		t.Fatalf("directory leaked a blocked party: %+v", page)
	}
	if err := store.UnblockAccount(ctx, applicant.ID, leader.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE party_join_requests
		SET expires_at = statement_timestamp() - INTERVAL '1 second' WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	approve(old, http.StatusNotFound)
	fresh := apply()
	if fresh.ID == old.ID {
		t.Fatal("expired application was reused")
	}
	roomTestRequest(t, ctx, worker, http.MethodPatch, path, applicant.AccessToken,
		`{"listed":false}`, http.StatusForbidden, nil)
	roomTestRequest(t, ctx, worker, http.MethodPatch, path, leader.AccessToken,
		`{"join_policy":"invite","listed":false}`, http.StatusNoContent, nil)
	if page := list(); len(page.Parties) != 0 {
		t.Fatalf("directory retained an unlisted party: %+v", page)
	}
	approve(fresh, http.StatusForbidden)
	if rows, err := store.PartyJoinRequests(ctx, party.ID, leader.ID); err != nil || len(rows) != 0 {
		t.Fatalf("policy change retained pending applications: %+v %v", rows, err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, path+"/join", applicant.AccessToken, "", http.StatusForbidden, nil)
}
