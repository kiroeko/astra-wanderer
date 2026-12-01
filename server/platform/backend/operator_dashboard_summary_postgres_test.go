package backend

import (
	"context"
	"crypto/rand"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresDashboardSummaryBoundsRemoteRoomPreviews(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	_, worker, entry, direct := roomTestHostsWithWorker(t, ctx, store)
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	player, _ := roomTestPlayer(t, ctx, store)
	var roomIDs []string
	for index := range overviewRoomLimit + 4 {
		owner, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: "Overview owner", Password: rand.Text()}, Player)
		if err != nil {
			t.Fatal(err)
		}
		view, err := worker.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: fmt.Sprintf("Overview room %d", index), Mode: "listing"}, "", false)
		if err != nil {
			t.Fatal(err)
		}
		roomIDs = append(roomIDs, view.ID)
	}
	slices.Sort(roomIDs)
	type overview struct {
		ActiveRooms int                `json:"active_rooms"`
		SampledAt   string             `json:"sampled_at"`
		Node        roomdirectory.Node `json:"node"`
		Rooms       []dashboardPreview
	}
	var first, again overview
	const path = "/v1/admin/dashboard/summary"
	data := accountSecurityRequest(t, ctx, entry, operator.AccessToken, http.MethodGet, path+"?node="+worker.node.ID, "", "", 200, &first)
	if first.ActiveRooms != len(roomIDs) || first.Node.ID != worker.node.ID ||
		len(first.Rooms) != overviewRoomLimit || first.SampledAt == "" || strings.Contains(string(data), "\"members\"") ||
		strings.Contains(string(data), "\"owner\"") {
		t.Fatalf("unexpected or oversized preview: %s", data)
	}
	for index, room := range first.Rooms {
		if room.ID != roomIDs[index] || room.Capacity == 0 || room.Mode != "listing" {
			t.Fatalf("wrong bounded preview at %d: %+v", index, room)
		}
	}
	roomTestRequest(t, ctx, direct, http.MethodGet, path, operator.AccessToken, "", http.StatusOK, &again)
	if again.SampledAt != first.SampledAt {
		t.Fatalf("consecutive requests did not share the same database snapshot: %s, %s", first.SampledAt, again.SampledAt)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, path+"?node="+worker.node.ID+"&extra=1", operator.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, path, player.AccessToken, "", http.StatusForbidden, nil)
}
