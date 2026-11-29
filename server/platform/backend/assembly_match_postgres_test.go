package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	matchhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/matchmaking"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/matchmaking"
)

func TestPostgresStandaloneMatchTickets(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx := t.Context()
	session, character := roomTestPlayer(t, ctx, fixture)
	mode := useMatchPolicy(rand.Text(), MatchPolicy{})
	rooms, err := NewRooms(nil, directory.Node{ID: rand.Text(), Role: directory.NodeMatchmaker, API: "http://127.0.0.1:7980"}, []Mode{mode})
	if err != nil {
		t.Fatal(err)
	}
	// The queue accepts requests on a gateway without a local room worker.
	settings := func(context.Context) (MatchQueueSettings, error) {
		return MatchQueueSettings{MaxGroups: 16, TicketLife: 30 * time.Second}, nil
	}
	if _, err := NewMatchmaker(fixture.DB(), rooms, fixture.matchCharacters, settings, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("match gateway started without a room directory: %v", err)
	}
	if err := publishTestCluster(ctx, rooms, fixture, rand.Text()+rand.Text(), HostClusterOptions{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, stop := context.WithTimeout(context.Background(), 3*time.Second)
		defer stop()
		if err := rooms.ReleaseHost(cleanup); err != nil {
			t.Errorf("release match gateway lease: %v", err)
		}
	})
	matcher, err := NewMatchmaker(fixture.DB(), rooms, fixture.matchCharacters, settings, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	player, _ := standalonePolicies(t, fixture.DB(), mux)
	if err := matchhttp.RegisterTickets(player, matcher); err != nil {
		t.Fatal(err)
	}
	if err := matchhttp.RegisterOccupancy(player, matcher.Occupancy, nil); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()

	var ticket matchmaking.Status
	input := `{"mode":"` + mode.Key + `","character_id":"` + character.ID + `"}`
	roomTestRequest(t, ctx, host, "POST", "/v1/matchmaking", "", input, 401, nil)
	roomTestRequest(t, ctx, host, "POST", "/v1/matchmaking", session.AccessToken, input, 201, &ticket)
	if ticket.ID == "" || ticket.State != "queued" {
		t.Fatalf("unexpected ticket: %+v", ticket)
	}
	var current matchmaking.Status
	roomTestRequest(t, ctx, host, "GET", "/v1/matchmaking/current", session.AccessToken, "", 200, &current)
	if current.ID != ticket.ID || current.State != "queued" {
		t.Fatalf("persisted ticket: %+v", current)
	}
	roomTestRequest(t, ctx, host, "DELETE", "/v1/matchmaking/tickets/"+ticket.ID, session.AccessToken, "", 204, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/matchmaking/current", session.AccessToken, "", 200, &current)
	if current.ID != "" || current.State != "idle" {
		t.Fatalf("canceled ticket still current: %+v", current)
	}
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", session.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/admin/matchmaking/queues", "", "", 404, nil)
}
