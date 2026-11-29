package backend

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
)

func TestPostgresPartyWorldShareRespectsRosterAndExistingAccess(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	mode := Mode{Key: "party-world", Name: "Party World", PersonalWorld: true,
		PersonalAdmission: func(Character, *PersonalPosition) ([]byte, error) { return nil, nil },
		Options:           netcode.RoomOptions{Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil }}}
	small := mode
	small.Key = "small-party-world"
	small.Options.Config.MaxPlayers = 2
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, mode, small)

	var players [9]Session
	var characters [9]Character
	for i := range players {
		players[i], characters[i] = roomTestPlayer(t, ctx, store)
	}
	var party Party
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/parties", players[0].AccessToken,
		`{"capacity":8}`, http.StatusCreated, &party)
	if party.Capacity != 8 {
		t.Fatalf("created party has capacity %d", party.Capacity)
	}
	accept := func(i int) {
		t.Helper()
		invite, err := store.InviteParty(ctx, party.ID, players[0].ID, players[i].ID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.AcceptPartyInvite(ctx, players[i].ID, party.ID, invite.ID); err != nil {
			t.Fatal(err)
		}
	}
	for i := 1; i < 7; i++ {
		accept(i)
	}
	const base = "/v1/personal-worlds/party-world"
	var owner admission.Grant
	roomTestRequest(t, ctx, worker, http.MethodPost, base+"/open", players[0].AccessToken,
		fmt.Sprintf(`{"character_id":%q}`, characters[0].ID), http.StatusOK, &owner)
	shareBody := fmt.Sprintf(`{"party_id":%q}`, party.ID)
	visit := func(i, status int) admission.Grant {
		t.Helper()
		var grant admission.Grant
		var output any
		if status == http.StatusOK {
			output = &grant
		}
		roomTestRequest(t, ctx, entry, http.MethodPost, base+"/party/visit", players[i].AccessToken,
			fmt.Sprintf(`{"party_id":%q,"character_id":%q}`, party.ID, characters[i].ID), status, output)
		return grant
	}
	visit(2, http.StatusNotFound)
	visit(8, http.StatusNotFound)
	roomTestRequest(t, ctx, entry, http.MethodPost, base+"/party/share", players[2].AccessToken,
		shareBody, http.StatusForbidden, nil)
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/personal-worlds/"+small.Key+"/party/share", players[0].AccessToken,
		shareBody, http.StatusConflict, nil)
	visitors := "/v1/personal-worlds/" + owner.Room.WorldID + "/visitors/"
	roomTestRequest(t, ctx, worker, http.MethodPut, visitors+players[1].ID, players[0].AccessToken,
		`{"can_edit":true}`, http.StatusNoContent, nil)
	share := func() {
		t.Helper()
		var world PersonalWorld
		roomTestRequest(t, ctx, entry, http.MethodPost, base+"/party/share", players[0].AccessToken,
			shareBody, http.StatusOK, &world)
		if world.ID != owner.Room.WorldID || world.Owner != players[0].ID || !world.CanEdit {
			t.Fatalf("party share selected the wrong owner world: %+v", world)
		}
	}
	share()
	accept(7)
	visit(7, http.StatusNotFound)
	share()
	for i := 1; i < 8; i++ {
		world, err := store.personalWorld(ctx, owner.Room.WorldID, players[i].ID)
		if err != nil || world.CanEdit != (i == 1) {
			t.Fatalf("sharing changed the visit or edit grant for seat %d: %+v %v", i+1, world, err)
		}
		grant := visit(i, http.StatusOK)
		if grant.Room.ID != owner.Room.ID || grant.Room.WorldID != owner.Room.WorldID || grant.Character != characters[i].ID {
			t.Fatalf("party seat %d obtained a grant to the wrong authority: %+v", i+1, grant)
		}
	}
	roomTestRequest(t, ctx, worker, http.MethodPut, visitors+players[8].ID, players[0].AccessToken,
		`{"can_edit":false}`, http.StatusNoContent, nil)
	ordinaryVisit := "/v1/personal-worlds/" + owner.Room.WorldID + "/visit"
	outsideBody := fmt.Sprintf(`{"character_id":%q}`, characters[8].ID)
	roomTestRequest(t, ctx, entry, http.MethodPost, ordinaryVisit, players[8].AccessToken,
		outsideBody, http.StatusConflict, nil)
	roomTestRequest(t, ctx, entry, http.MethodDelete, visitors+players[2].ID, players[0].AccessToken,
		"", http.StatusNoContent, nil)
	visit(2, http.StatusNotFound)
	var outside admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, ordinaryVisit, players[8].AccessToken,
		outsideBody, http.StatusOK, &outside)
	if outside.Room.ID != owner.Room.ID {
		t.Fatalf("revocation released a different room seat: %+v", outside)
	}
	if err := store.LeaveParty(ctx, players[0].ID, party.ID); err != nil {
		t.Fatal(err)
	}
	visit(3, http.StatusNotFound)
	if world, err := store.personalWorld(ctx, owner.Room.WorldID, players[3].ID); err != nil || world.Owner != players[0].ID {
		t.Fatalf("changing party leader changed the explicit world grant: %+v %v", world, err)
	}
}
