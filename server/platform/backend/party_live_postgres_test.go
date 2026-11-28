package backend

import (
	"bufio"
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func TestPostgresPartyLiveAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	member, alternate := presenceTestSessions(t, ctx, store)
	outsider := roomTestSession(t, ctx, store, Player, "game")
	party, err := store.CreatePartyWithSettings(ctx, owner.ID, 3, PartySettings{JoinPolicy: PartyOpen})
	if err != nil {
		t.Fatal(err)
	}
	path := "/v1/parties/" + party.ID
	call := func(host *httptest.Server, method, suffix string, user Session, body string, code int) {
		t.Helper()
		roomTestRequest(t, ctx, host, method, path+suffix, user.AccessToken, body, code, nil)
	}
	poll := func() {
		t.Helper()
		for _, host := range []*httptest.Server{entry, worker} {
			if err := host.Config.Handler.(*API).pollLive(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	roster := func(stream *bufio.Reader, event, leader string, count int) {
		t.Helper()
		var body struct{ Party *Party }
		readPresenceEvent(t, stream, event, &body)
		if body.Party == nil || body.Party.ID != party.ID || body.Party.LeaderID != leader ||
			len(body.Party.Members) != count {
			t.Fatalf("wrong roster event %q: %+v", event, body.Party)
		}
	}
	end := func(stream *bufio.Reader, want string) {
		t.Helper()
		var body map[string]string
		readPresenceEvent(t, stream, "party_ended", &body)
		if body["party_id"] != party.ID || body["reason"] != want {
			t.Fatalf("wrong end event: %+v", body)
		}
	}
	send := func(host *httptest.Server, user Session, op int64, data []byte, code int) {
		t.Helper()
		body, err := json.Marshal(PartyDataSend{OpCode: op, Data: data})
		if err != nil {
			t.Fatal(err)
		}
		call(host, http.MethodPost, "/data", user, string(body), code)
	}
	received := func(stream *bufio.Reader, sender string, sequence uint64, op int64, data []byte) {
		t.Helper()
		var got PartyData
		readPresenceEvent(t, stream, "party_data", &got)
		if got.PartyID != party.ID || got.SenderAccountID != sender || got.Sequence != sequence ||
			got.OpCode != op || !slices.Equal(got.Data, data) {
			t.Fatalf("wrong relayed message: %+v", got)
		}
	}
	ownerStream, stopOwner := openPartyTestStream(t, ctx, entry, owner)
	defer stopOwner()
	roster(ownerStream, "party_snapshot", owner.ID, 1)
	memberStream, stopMember := openPartyTestStream(t, ctx, worker, member)
	defer stopMember()
	var empty struct{ Party *Party }
	readPresenceEvent(t, memberStream, "party_snapshot", &empty)
	if empty.Party != nil {
		t.Fatalf("nonmember stream saw the private roster: %+v", empty.Party)
	}
	send(worker, outsider, 1, []byte("not a member"), http.StatusForbidden)
	call(entry, http.MethodPost, "/join", member, "", http.StatusOK)
	poll()
	roster(ownerStream, "party_roster", owner.ID, 2)
	roster(memberStream, "party_snapshot", owner.ID, 2)
	send(entry, owner, 1, make([]byte, maxPartyDataBytes+1), http.StatusBadRequest)
	binary := []byte{0, 255, 10, 13, 42}
	send(worker, owner, -8, binary, http.StatusNoContent)
	poll()
	received(memberStream, owner.ID, 1, -8, binary)

	// Opening another current session does not replay the previously sent frame.
	newStream, stopNew := openPartyTestStream(t, ctx, entry, alternate)
	defer stopNew()
	roster(newStream, "party_snapshot", owner.ID, 2)
	send(worker, member, 19, nil, http.StatusNoContent)
	poll()
	received(newStream, member.ID, 2, 19, nil)
	received(ownerStream, member.ID, 2, 19, nil)

	// Revoke one game login and leave the other connected.
	roomTestRequest(t, ctx, worker, http.MethodDelete, "/v1/sessions/current", alternate.AccessToken,
		"", http.StatusNoContent, nil)
	send(entry, owner, 3, []byte("only current sessions"), http.StatusNoContent)
	poll()
	received(memberStream, owner.ID, 3, 3, []byte("only current sessions"))
	assertPresenceStreamClosed(t, newStream)

	// The worker never reads the queued message before removal. Even if
	// membership is re-established with the same party id, its old lane ends.
	send(entry, owner, 4, []byte("pre-removal data"), http.StatusNoContent)
	call(entry, http.MethodDelete, "/members/"+member.ID, owner, "", http.StatusNoContent)
	send(worker, member, 5, []byte("former member"), http.StatusForbidden)
	call(entry, http.MethodPost, "/join", member, "", http.StatusOK)
	poll()
	end(memberStream, "membership_ended")
	roster(memberStream, "party_snapshot", owner.ID, 2)
	send(entry, owner, 6, []byte("new membership"), http.StatusNoContent)
	poll()
	received(memberStream, owner.ID, 5, 6, []byte("new membership"))
	call(worker, http.MethodPatch, "/leader", owner, `{"account_id":"`+member.ID+`"}`, http.StatusNoContent)
	poll()
	for _, stream := range []*bufio.Reader{ownerStream, memberStream} {
		roster(stream, "party_roster", member.ID, 2)
		var event map[string]string
		readPresenceEvent(t, stream, "party_leader", &event)
		if event["party_id"] != party.ID || event["leader_id"] != member.ID {
			t.Fatalf("invalid leadership event: %+v", event)
		}
	}
	call(worker, http.MethodDelete, "", member, "", http.StatusNoContent)
	poll()
	end(ownerStream, "closed")
	end(memberStream, "closed")
	send(entry, owner, 7, binary, http.StatusForbidden)
}

func TestPostgresPartyDataBounds(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store)
	owner := roomTestSession(t, ctx, store, Player, "game")
	member := roomTestSession(t, ctx, store, Player, "game")
	party, err := store.CreatePartyWithSettings(ctx, owner.ID, 2, PartySettings{JoinPolicy: PartyOpen})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, worker, http.MethodPost, "/v1/parties/"+party.ID+"/join", member.AccessToken,
		"", http.StatusOK, nil)
	baseline, err := store.readPartyStream(ctx, member.Identity, partyView{}, 0)
	if err != nil {
		t.Fatal(err)
	}
	send := func() error {
		return store.SendPartyData(ctx, owner.Identity, party.ID, PartyDataSend{Data: []byte("short-lived relay")})
	}
	for range maxPartyDataRate {
		if err := send(); err != nil {
			t.Fatal(err)
		}
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/parties/"+party.ID+"/data", owner.AccessToken,
		`{"data":"YQ=="}`, http.StatusTooManyRequests, nil)
	total := maxPartyDataRetained + maxPartyDataRate
	for i := maxPartyDataRate; i < total; i++ {
		if i%maxPartyDataRate == 0 {
			if _, err := store.db.ExecContext(ctx, `UPDATE party_data_messages
				SET created_at = statement_timestamp() - INTERVAL '2 seconds' WHERE party_id = $1`, party.ID); err != nil {
				t.Fatal(err)
			}
		}
		if err := send(); err != nil {
			t.Fatal(err)
		}
	}
	cursor, delivered := uint64(0), 0
	for cursor < uint64(total) {
		next, err := store.readPartyStream(ctx, member.Identity, baseline.view, cursor)
		if err != nil || next.gap != (cursor == 0) || len(next.data) > maxPartyDataRead || next.cursor <= cursor {
			t.Fatalf("wrong relay gap or batch: %+v %v", next, err)
		}
		cursor = next.cursor
		delivered += len(next.data)
	}
	if delivered != maxPartyDataRetained {
		t.Fatalf("relay retained %d messages, want %d", delivered, maxPartyDataRetained)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE party_data_messages
		SET created_at = statement_timestamp() - INTERVAL '11 seconds' WHERE party_id = $1`, party.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.prunePartyData(ctx); err != nil {
		t.Fatal(err)
	}
	expired, err := store.readPartyStream(ctx, member.Identity, baseline.view, 0)
	if err != nil || !expired.gap || expired.cursor != uint64(total) || len(expired.data) != 0 {
		t.Fatalf("an expired relay remained visible or failed to advance: %+v %v", expired, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE parties SET relay_sequence = $1 WHERE id = $2`,
		uint64(math.MaxUint64-1), party.ID); err != nil {
		t.Fatal(err)
	}
	if err := send(); err != nil {
		t.Fatalf("the durable relay must retain the unsigned protocol sequence range: %v", err)
	}
	last, err := store.readPartyStream(ctx, member.Identity, baseline.view, math.MaxUint64-1)
	if err != nil || last.cursor != math.MaxUint64 || last.gap || len(last.data) != 1 || last.data[0].Sequence != math.MaxUint64 {
		t.Fatalf("wrong high relay sequence: %+v, %v", last, err)
	}
}

func openPartyTestStream(t *testing.T, ctx context.Context, host *httptest.Server, player Session) (*bufio.Reader, func()) {
	t.Helper()
	connection, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	req, err := http.NewRequestWithContext(connection, http.MethodGet, host.URL+"/v1/parties/live", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+player.AccessToken)
	req.Header.Set("Last-Event-ID", "0")
	resp, err := host.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" ||
		resp.Header.Get("Cache-Control") != "no-store" {
		_ = resp.Body.Close()
		t.Fatalf("party SSE returned HTTP %d %v", resp.StatusCode, resp.Header)
	}
	return bufio.NewReader(resp.Body), func() { cancel(); _ = resp.Body.Close() }
}
