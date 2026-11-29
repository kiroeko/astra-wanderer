package backend

import (
	"context"
	"crypto/rand"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresRoomListingRecoveryPreservesAuthorityAndSeats(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	key := rand.Text() + rand.Text()
	mode := useMatchPolicy("listing", MatchPolicy{})
	mode.Labels = []string{"phase", "zone"}
	mode.Options.Config.MaxPlayers = 3
	mode.Options.NewWorld = func([]byte) (netcode.World, error) { return lateRoomWorld{}, nil }
	entryRooms, entry, _ := lateRoomTestHost(t, ctx, store, key, mode, "east", nil)
	ownerRooms, _, wire := lateRoomTestHost(t, ctx, store, key, mode, "west", nil)
	go entry.Config.Handler.(*API).RunLive(ctx)

	owner, _ := roomTestPlayer(t, ctx, store)
	activePlayer, active := roomTestPlayer(t, ctx, store)
	pendingPlayer, pending := roomTestPlayer(t, ctx, store)
	visitor, visitorCharacter := roomTestPlayer(t, ctx, store)
	phase, privatePhase := rand.Text(), rand.Text()
	original := roomdirectory.CreateRoom{Name: "Recover same room", Mode: mode.Key, Labels: map[string]string{"phase": rand.Text(), "zone": "west"}}
	requestKey := rand.Text()
	recovering, err := ownerRooms.create(ctx, owner.ID, original, requestKey, false)
	if err != nil {
		t.Fatal(err)
	}
	currentLabels := map[string]string{"phase": phase}
	if _, err := ownerRooms.UpdateListing(ctx, recovering.ID, owner.ID, false, roomdirectory.RoomListingUpdate{Labels: currentLabels}); err != nil {
		t.Fatal(err)
	}
	private, err := ownerRooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Owner only", Mode: mode.Key,
		Unlisted: true, Labels: map[string]string{"phase": privatePhase}}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	sibling, err := ownerRooms.create(ctx, owner.ID, roomdirectory.CreateRoom{Name: "Still listed but locked", Mode: mode.Key,
		Labels: currentLabels}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	accepting := false
	if _, err := ownerRooms.UpdateAdmission(ctx, sibling.ID, owner.ID, false, RoomAdmissionUpdate{Accepting: &accepting}); err != nil {
		t.Fatal(err)
	}
	other, err := entryRooms.create(ctx, visitor.ID, roomdirectory.CreateRoom{Name: "Other host", Mode: mode.Key,
		Labels: map[string]string{"phase": rand.Text()}}, "", false)
	if err != nil {
		t.Fatal(err)
	}
	reservePath := "/v1/rooms/" + recovering.ID + "/reservations"
	reserve := func(player Session, character string) admission.Grant {
		t.Helper()
		var grant admission.Grant
		roomTestRequest(t, ctx, entry, http.MethodPost, reservePath, player.AccessToken,
			fmt.Sprintf(`{"character_id":%q}`, character), http.StatusCreated, &grant)
		return grant
	}
	connectedGrant := reserve(activePlayer, active.ID)
	wire.join(t, ctx, 1, connectedGrant)
	pendingGrant := reserve(pendingPlayer, pending.ID)
	running, found := ownerRooms.localRoom(recovering.ID)
	if !found {
		t.Fatal("fixture room is not running")
	}
	epoch, activeActor := running.Epoch(), netcode.ActorID(0)
	for _, member := range running.Members() {
		if member.Principal == active.ID && member.State == netcode.MemberConnected {
			activeActor = member.Actor
		}
	}
	if activeActor == 0 {
		t.Fatal("fixture actor did not connect")
	}
	assertAuthority := func() {
		t.Helper()
		for _, character := range []string{active.ID, pending.ID} {
			var room string
			if err := store.db.QueryRowContext(ctx, `SELECT room_id FROM hosted_seats WHERE character_id = $1`,
				character).Scan(&room); err != nil || room != recovering.ID {
				t.Fatalf("projection repair changed authoritative seat %s: room=%q, %v", character, room, err)
			}
		}
		if actual, ok := ownerRooms.localRoom(recovering.ID); !ok || actual != running || actual.Epoch() != epoch || actual.Closed() {
			t.Fatal("repair replaced the authoritative room")
		}
		for _, member := range running.Members() {
			if member.Principal == active.ID && member.Actor == activeActor && member.State == netcode.MemberConnected {
				return
			}
		}
		t.Fatal("repair detached the original actor")
	}
	discovery := func(player Session, path, target string, want bool) {
		t.Helper()
		var rooms []roomdirectory.RoomView
		method, body := http.MethodGet, ""
		if path == "/v1/rooms/lookup" {
			method, body = http.MethodPost, fmt.Sprintf(`{"ids":[%q]}`, target)
		}
		roomTestRequest(t, ctx, entry, method, path, player.AccessToken, body, http.StatusOK, &rooms)
		hasTarget := slices.ContainsFunc(rooms, func(room roomdirectory.RoomView) bool {
			return room.ID == target
		})
		if hasTarget != want {
			t.Fatalf("%s visibility for %s was %t, want %t", path, target, hasTarget, want)
		}
		if index := slices.IndexFunc(rooms, func(room roomdirectory.RoomView) bool { return room.ID == target }); index != -1 && target == recovering.ID {
			room := rooms[index]
			if room.Node.ID != ownerRooms.node.ID || room.Name != original.Name || room.Owner != owner.ID ||
				!maps.Equal(room.Labels, currentLabels) || room.Capacity != 3 || room.Unlisted {
				t.Fatalf("restored discovery changed the room metadata: %+v", room)
			}
		}
	}
	publicVisibility := func(listed bool) {
		t.Helper()
		discovery(visitor, "/v1/rooms?mode=listing", recovering.ID, listed)
		discovery(visitor, "/v1/rooms?mode=listing&label.phase="+phase, recovering.ID, listed)
		discovery(visitor, "/v1/rooms?mode=listing&label.phase="+original.Labels["phase"], recovering.ID, false)
		discovery(visitor, "/v1/rooms/lookup", recovering.ID, listed)
	}
	privateVisibility := func(listed bool) {
		t.Helper()
		discovery(owner, "/v1/rooms?mode=listing&label.phase="+privatePhase, private.ID, listed)
		discovery(owner, "/v1/rooms/lookup", private.ID, listed)
		discovery(visitor, "/v1/rooms?mode=listing&label.phase="+privatePhase, private.ID, false)
		discovery(visitor, "/v1/rooms/lookup", private.ID, false)
	}

	publicVisibility(true)
	privateVisibility(true)
	removeRoomListingFixture(t, ctx, store, recovering.ID, private.ID)
	publicVisibility(false)
	privateVisibility(false)
	assertAuthority()
	var byID roomdirectory.RoomView
	roomTestRequest(t, ctx, entry, http.MethodGet, "/v1/rooms/"+recovering.ID, visitor.AccessToken, "", http.StatusOK, &byID)
	if byID.ID != recovering.ID || !maps.Equal(byID.Labels, currentLabels) {
		t.Fatalf("authoritative lookup changed with discovery: %+v", byID)
	}
	replayed := reserve(pendingPlayer, pending.ID)
	if replayed.Ticket != pendingGrant.Ticket || !replayed.ExpiresAt.Equal(pendingGrant.ExpiresAt) {
		t.Fatal("missing listing replaced the original pending grant")
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/"+other.ID+"/reservations", pendingPlayer.AccessToken,
		fmt.Sprintf(`{"character_id":%q}`, pending.ID), http.StatusConflict, nil)
	option := JoinRoomFilter{Mode: mode.Key, Labels: currentLabels}
	var filteredGrant admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/join", visitor.AccessToken,
		existingJoinRequest(t, visitorCharacter.ID, option), http.StatusCreated, &filteredGrant)
	if filteredGrant.Room.ID != recovering.ID {
		t.Fatal("filtered admission did not use the authoritative room while its public listing was absent")
	}

	stream, stop := openLobbyStream(t, ctx, entry, visitor, phase)
	defer stop()
	baseline := readLobbyStream(t, stream, "rooms_snapshot")
	if !slices.Equal(lookupRoomIDs(baseline.Rooms), []string{sibling.ID}) {
		t.Fatalf("missing room leaked into the lobby baseline: %v", lookupRoomIDs(baseline.Rooms))
	}
	revision := func() uint64 {
		t.Helper()
		topic := roomdirectory.ModeTopic(mode.Key)
		values := map[string]uint64{topic: 0}
		if err := store.liveVersions(ctx, values); err != nil {
			t.Fatal(err)
		}
		return values[topic]
	}
	before := revision()
	if err := ownerRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	restored := revision()
	if restored <= before {
		t.Fatal("restored publication did not wake the lobby")
	}
	patch := readLobbyStream(t, stream, "rooms_patch")
	if !slices.Equal(lookupRoomIDs(patch.Upsert), []string{recovering.ID}) || len(patch.Remove) != 0 {
		t.Fatalf("recovery did not republish the original room to the lobby: %+v", patch)
	}
	publicVisibility(true)
	privateVisibility(true)
	assertAuthority()
	if err := ownerRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	if revision() != restored {
		t.Fatal("an unchanged maintenance run emitted another publication")
	}

	removeRoomListingFixture(t, ctx, store, recovering.ID)
	if err := ownerRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	publicVisibility(true)
	recreated, err := entryRooms.Create(ctx, owner.ID, original, requestKey)
	if err != nil || recreated.ID != recovering.ID || !maps.Equal(recreated.Labels, currentLabels) {
		t.Fatalf("original creation request did not resolve to the restored room: %+v, %v", recreated, err)
	}
	wire.join(t, ctx, 2, pendingGrant)
	assertAuthority()
	var recoveredGrant admission.Grant
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/join", visitor.AccessToken,
		existingJoinRequest(t, visitorCharacter.ID, option), http.StatusCreated, &recoveredGrant)
	if recoveredGrant.Room.ID != recovering.ID || recoveredGrant.Ticket != filteredGrant.Ticket ||
		!recoveredGrant.ExpiresAt.Equal(filteredGrant.ExpiresAt) {
		t.Fatal("repair changed the slot issued while the public listing was absent")
	}
}

func TestPostgresRoomListingRecoveryDoesNotRepublishClosedExpiredOrChildRooms(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	childMode := useMatchPolicy(rand.Text(), MatchPolicy{})
	childMode.Name, childMode.Parent = "Linked", "listing"
	entryRooms, ownerRooms, entry, _ := roomTestHostsWithWorker(t, ctx, store, childMode)
	owner := roomTestSession(t, ctx, store, Player, "game")
	closed := makeLookupRoom(t, ctx, ownerRooms, owner.ID, "listing", "", false)
	expired := makeLookupRoom(t, ctx, ownerRooms, owner.ID, "listing", "", false)
	child := makeLookupRoom(t, ctx, ownerRooms, owner.ID, childMode.Key, expired, true)
	assertMissing := func(ids ...string) {
		t.Helper()
		var published int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM room_listings WHERE room_id = ANY($1::varchar[])`, ids).
			Scan(&published); err != nil || published != 0 {
			t.Fatalf("unavailable room appeared in discovery: publications=%d, %v", published, err)
		}
	}
	assertMissing(child)
	removeRoomListingFixture(t, ctx, store, closed)
	roomTestRequest(t, ctx, entry, http.MethodDelete, "/v1/rooms/"+closed, owner.AccessToken, "", http.StatusNoContent, nil)
	if err := ownerRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	assertMissing(closed, child)

	removeRoomListingFixture(t, ctx, store, expired)
	if _, err := store.db.ExecContext(ctx, `UPDATE room_hosts SET lease_until = clock_timestamp() - INTERVAL '1 second'
		WHERE id = $1`, ownerRooms.node.ID); err != nil {
		t.Fatal(err)
	}
	// The owner process still has its runtime room and a local lease deadline.
	// The directory transaction must use the database clock and incarnation.
	if err := ownerRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	if err := entryRooms.refreshDirectory(ctx); err != nil {
		t.Fatal(err)
	}
	assertMissing(closed, expired, child)
	var rooms []roomdirectory.RoomView
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/rooms/lookup", owner.AccessToken,
		fmt.Sprintf(`{"ids":[%q,%q,%q]}`, closed, expired, child), http.StatusOK, &rooms)
	if len(rooms) != 0 {
		t.Fatalf("room lookup found a closed, expired, or linked room: %v", lookupRoomIDs(rooms))
	}
}

func removeRoomListingFixture(t *testing.T, ctx context.Context, store *Store, ids ...string) {
	t.Helper()
	result, err := store.db.ExecContext(ctx, `DELETE FROM room_listings WHERE room_id = ANY($1::varchar[])`, ids)
	if err != nil {
		t.Fatal(err)
	}
	affected, err := result.RowsAffected()
	if err != nil || affected != int64(len(ids)) {
		t.Fatalf("fixture did not delete its discovery projections: affected=%d, %v", affected, err)
	}
}
