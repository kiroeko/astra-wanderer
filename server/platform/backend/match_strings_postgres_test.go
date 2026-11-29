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

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresMatchStringFiltersAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	config := netcode.DefaultRoomConfig()
	config.MaxPlayers = 2
	const mode = "string-test"
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, Mode{
		Key: mode, Labels: []string{"phase"}, StringProperties: map[string][]string{
			"role": {"fighter", "healer", "scout"}, "locale": {},
		},
		Options: netcode.RoomOptions{Config: config, NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }},
	})
	owner, ownerCharacter := roomTestPlayer(t, ctx, store)
	oneWay, oneWayCharacter := roomTestPlayer(t, ctx, store)
	wrongCase, wrongCaseCharacter := roomTestPlayer(t, ctx, store)
	peer, peerCharacter := roomTestPlayer(t, ctx, store)
	var modes []ModeView
	roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/modes", owner.AccessToken, "", http.StatusOK, &modes)
	index := slices.IndexFunc(modes, func(item ModeView) bool { return item.Key == mode })
	if index < 0 || !slices.Equal(modes[index].StringProperties["role"], []string{"fighter", "healer", "scout"}) ||
		modes[index].StringProperties["locale"] == nil || len(modes[index].StringProperties["locale"]) != 0 {
		t.Fatalf("mode did not advertise enum and unrestricted properties: %+v", modes)
	}
	label := rand.Text()
	request := func(character Character, role, locale string, filters map[string][]string) matchmaking.Request {
		return matchmaking.Request{Mode: mode, CharacterID: character.ID, Labels: map[string]string{"phase": label},
			StringProperties: map[string]string{"role": role, "locale": locale}, StringFilters: filters}
	}
	const path = "/v1/matchmaking"
	submit := func(host *httptest.Server, player Session, request matchmaking.Request, code int) matchmaking.Status {
		t.Helper()
		body, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var reply matchmaking.Status
		roomTestRequest(t, ctx, host, http.MethodPost, path, player.AccessToken, string(body), code, &reply)
		return reply
	}
	invalid := []matchmaking.Request{
		{StringProperties: map[string]string{"unknown": "yes"}},
		{StringProperties: map[string]string{"role": "string-outside-the-enum"}},
		{StringProperties: map[string]string{"locale": "with whitespace"}},
		{StringFilters: map[string][]string{"role": {}}},
		{StringFilters: map[string][]string{"locale": make([]string, maxMatchStringValues+1)}},
		{StringFilters: map[string][]string{"role": {"healer", "unregistered"}}},
		{RoomID: rand.Text(), StringFilters: map[string][]string{"role": {"healer"}}},
	}
	for _, ticket := range invalid {
		ticket.Mode, ticket.CharacterID = mode, ownerCharacter.ID
		submit(entry, owner, ticket, http.StatusBadRequest)
	}
	first := request(ownerCharacter, "healer", "Zh", map[string][]string{"role": {"scout", "fighter"}, "locale": {"Zh"}})
	queued := submit(entry, owner, first, http.StatusCreated)
	if queued.State != "queued" || queued.ID == "" {
		t.Fatalf("first ticket was not queued: %+v", queued)
	}
	retry := request(ownerCharacter, "healer", "Zh", map[string][]string{"locale": {"Zh"}, "role": {"fighter", "scout", "fighter"}})
	if same := submit(worker, owner, retry, http.StatusCreated); same.ID != queued.ID || same.State != "queued" || !same.ExpiresAt.Equal(queued.ExpiresAt) {
		t.Fatalf("reordered allowed set changed the durable ticket: %+v vs %+v", queued, same)
	}
	retry.StringFilters["role"] = []string{"scout"}
	submit(worker, owner, retry, http.StatusConflict)
	workerMatcher := &worker.Config.Handler.(*API).matcher
	if ticket, _, err := workerMatcher.queue().TicketFor(ctx, owner.ID); err != nil || ticket == nil ||
		!slices.Equal(ticket.Data.Request.StringFilters["role"], []string{"fighter", "scout"}) {
		t.Fatalf("other host did not read the canonical filters from PostgreSQL: %+v %v", ticket, err)
	}

	for _, candidate := range []struct {
		user    Session
		request matchmaking.Request
	}{
		{oneWay, request(oneWayCharacter, "fighter", "Zh", map[string][]string{"role": {"scout"}})},
		{wrongCase, request(wrongCaseCharacter, "scout", "zh", map[string][]string{"role": {"healer"}})},
	} {
		if state := submit(worker, candidate.user, candidate.request, http.StatusCreated); state.State != "queued" {
			t.Fatalf("incompatible fixture did not stay queued: %+v", state)
		}
	}
	compatible := request(peerCharacter, "scout", "Zh", map[string][]string{"role": {"healer"}})
	found := submit(worker, peer, compatible, http.StatusCreated)
	if found.State != "matched" || found.Grant == nil || found.Grant.Room.Labels["phase"] != label || len(found.Grant.Room.Labels) != 1 {
		t.Fatalf("compatible cross-host request failed or copied ticket properties into the room: %+v", found)
	}
	var matched matchmaking.Status
	roomTestRequest(t, ctx, entry, http.MethodGet, path+"/current", owner.AccessToken, "", http.StatusOK, &matched)
	if matched.State != "matched" || matched.Grant == nil || matched.Grant.Room.ID != found.Grant.Room.ID {
		t.Fatalf("the oldest ticket was not matched with its compatible peer: %+v", matched)
	}
	for _, rejected := range []Session{oneWay, wrongCase} {
		var pending matchmaking.Status
		roomTestRequest(t, ctx, entry, http.MethodGet, path+"/current", rejected.AccessToken, "", http.StatusOK, &pending)
		if pending.State != "queued" {
			t.Fatalf("an incompatible candidate did not keep its queue position: %+v", pending)
		}
	}
}
