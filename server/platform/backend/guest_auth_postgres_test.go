package backend

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/admission"
	roomdirectory "github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

const (
	guestFixtureStorage = "/v1/storage/guest-fixture-saves/progress"
	guestFixtureLogin   = "/v1/sessions/guest"
	guestFixtureUpgrade = "/v1/accounts/guest/upgrade"
)

func TestPostgresGuestUpgradePreservesProgressAcrossHosts(t *testing.T) {
	leftStore, rightStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	left, right := guestTestHost(t, leftStore, enableGuestFixture), guestTestHost(t, rightStore, enableGuestFixture)
	key := guestTestKey()
	created := startGuestFixture(t, ctx, left, key, "Guest with progress")
	resumed := startGuestFixture(t, ctx, right, key, "")
	if created.ID != resumed.ID || created.SessionID == resumed.SessionID || resumed.DisplayName != created.DisplayName {
		t.Fatal("resuming on another host did not issue a distinct session for the same guest")
	}
	operator := roomTestSession(t, ctx, rightStore, Admin, "operator")
	profilePath := "/v1/admin/accounts/" + created.ID
	var profile operatorAccountProfile
	guestTestRequest(t, ctx, right, http.MethodGet, profilePath, operator.AccessToken, nil, http.StatusOK, &profile)
	if !profile.Account.Guest || profile.Account.Username != "" || profile.Account.EmailVerified != nil {
		t.Fatal("operator profile did not identify a guest with no email")
	}
	guestTestRequest(t, ctx, right, http.MethodPatch, profilePath+"/role", operator.AccessToken,
		map[string]Role{"role": Moderator}, http.StatusConflict, nil)
	character, object := saveGuestFixture(t, ctx, left, leftStore, created)
	assertGuestFixture(t, ctx, right, resumed, character, object)
	go func() { _ = left.Config.Handler.(*API).rooms.network.Run(ctx) }()
	var room roomdirectory.RoomView
	guestTestRequest(t, ctx, left, http.MethodPost, "/v1/rooms", created.AccessToken,
		roomdirectory.CreateRoom{Name: "Guest fixture room", Mode: "guest-fixture"}, http.StatusCreated, &room)
	reserve := func() admission.Grant {
		t.Helper()
		var grant admission.Grant
		guestTestRequest(t, ctx, left, http.MethodPost, "/v1/rooms/"+room.ID+"/reservations", created.AccessToken,
			map[string]string{"character_id": character.ID}, http.StatusCreated, &grant)
		return grant
	}
	before := reserve()

	username := strings.ToLower(rand.Text())
	password := rand.Text()
	upgrade := map[string]string{"guest_key": key, "username": strings.ToUpper(username), "password": password}
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, "", upgrade, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, created.AccessToken,
		map[string]string{"guest_key": guestTestKey(), "username": username, "password": password}, http.StatusForbidden, nil)
	occupied, err := rightStore.CreateAccount(ctx, identity.PasswordRegistration{Username: rand.Text(), DisplayName: "Occupied username", Password: rand.Text()}, Player)
	if err != nil {
		t.Fatal(err)
	}
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, created.AccessToken,
		map[string]string{"guest_key": key, "username": strings.ToUpper(occupied.Username), "password": password}, http.StatusConflict, nil)
	assertGuestFixture(t, ctx, right, resumed, character, object)

	var converted Account
	guestTestRequest(t, ctx, left, http.MethodPost, guestFixtureUpgrade, created.AccessToken, upgrade, http.StatusOK, &converted)
	if converted.ID != created.ID || converted.Role != Player || converted.Username != username || converted.Guest ||
		converted.DisplayName != created.DisplayName {
		t.Fatalf("wrong upgraded account: %+v", converted)
	}
	if after := reserve(); before.Ticket == "" || after.Ticket != before.Ticket || after.Character != character.ID ||
		after.Room.ID != room.ID || !after.ExpiresAt.Equal(before.ExpiresAt) {
		t.Fatal("upgraded account did not keep its original room reservation")
	}
	var retained Identity
	guestTestRequest(t, ctx, right, http.MethodGet, "/v1/accounts/me", created.AccessToken, nil, http.StatusOK, &retained)
	if retained.ID != created.ID || retained.SessionID != created.SessionID || retained.Guest || retained.Username != username {
		t.Fatal("upgrade did not retain the authenticated session and expose its new identity")
	}
	var retried Account
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, created.AccessToken,
		map[string]string{"guest_key": key, "username": username, "password": password}, http.StatusOK, &retried)
	if retried != converted {
		t.Fatal("cross-host retry did not return the original upgraded account")
	}
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, created.AccessToken,
		map[string]string{"guest_key": key, "username": username, "password": rand.Text()}, http.StatusConflict, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, created.AccessToken,
		map[string]string{"guest_key": key, "username": rand.Text(), "password": password}, http.StatusConflict, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureLogin, "",
		map[string]string{"guest_key": key}, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureLogin, "",
		map[string]string{"guest_key": key, "display_name": "Attempt to reuse retired key"}, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, left, http.MethodGet, "/v1/accounts/me", resumed.AccessToken, nil, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, left, http.MethodPost, "/v1/sessions/refresh", "",
		map[string]string{"refresh_token": resumed.RefreshToken}, http.StatusUnauthorized, nil)

	var refreshed Session
	guestTestRequest(t, ctx, right, http.MethodPost, "/v1/sessions/refresh", "",
		map[string]string{"refresh_token": created.RefreshToken}, http.StatusOK, &refreshed)
	if refreshed.ID != created.ID || refreshed.SessionID != created.SessionID || refreshed.Guest || refreshed.Username != username {
		t.Fatal("upgrade did not preserve current refresh session")
	}
	assertGuestFixture(t, ctx, left, refreshed, character, object)
	var loggedIn Session
	guestTestRequest(t, ctx, right, http.MethodPost, "/v1/sessions", "",
		map[string]string{"username": username, "password": password}, http.StatusCreated, &loggedIn)
	if loggedIn.ID != created.ID || loggedIn.Guest || loggedIn.Role != Player {
		t.Fatal("the newly bound password did not sign in to the original account")
	}
	assertGuestFixture(t, ctx, right, loggedIn, character, object)
}

func TestPostgresGuestBootstrapAcrossHosts(t *testing.T) {
	leftStore, rightStore := testPostgresStore(t), testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	left, right := guestTestHost(t, leftStore, enableGuestFixture), guestTestHost(t, rightStore, enableGuestFixture)
	key := guestTestKey()
	guestTestRequest(t, ctx, left, http.MethodPost, guestFixtureLogin, "", map[string]string{"guest_key": key}, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, left, http.MethodPost, guestFixtureLogin, "", map[string]string{"guest_key": key + "="}, http.StatusBadRequest, nil)
	var sessions [2]Session
	t.Run("same key on two hosts", func(t *testing.T) {
		for index, host := range []*httptest.Server{left, right} {
			t.Run(host.URL, func(t *testing.T) {
				t.Parallel()
				sessions[index] = startGuestFixture(t, ctx, host, key, "Concurrent guest")
			})
		}
	})
	if sessions[0].ID != sessions[1].ID || sessions[0].SessionID == sessions[1].SessionID {
		t.Fatal("concurrent first use forked one guest key into distinct accounts")
	}
	guest := sessions[0]
	if _, err := rightStore.db.ExecContext(ctx, `UPDATE accounts SET banned_until = statement_timestamp()+INTERVAL '1 hour' WHERE id = $1`, guest.ID); err != nil {
		t.Fatal(err)
	}
	guestTestRequest(t, ctx, left, http.MethodPost, guestFixtureLogin, "",
		map[string]string{"guest_key": key, "display_name": "Banned guest"}, http.StatusUnauthorized, nil)
	guestTestRequest(t, ctx, right, http.MethodPost, guestFixtureUpgrade, guest.AccessToken,
		map[string]string{"guest_key": key, "username": rand.Text(), "password": rand.Text()}, http.StatusUnauthorized, nil)

	activeKey := guestTestKey()
	active := startGuestFixture(t, ctx, right, activeKey, "Still eligible to upgrade")
	disabled := guestTestHost(t, leftStore, nil)
	var unavailable struct {
		Code string `json:"code"`
	}
	guestTestRequest(t, ctx, disabled, http.MethodPost, guestFixtureLogin, "",
		map[string]string{"guest_key": activeKey}, http.StatusServiceUnavailable, &unavailable)
	if unavailable.Code != "guest_auth_unavailable" {
		t.Fatalf("disabled guest route returned %q", unavailable.Code)
	}
	var converted Account
	guestTestRequest(t, ctx, disabled, http.MethodPost, guestFixtureUpgrade, active.AccessToken,
		map[string]string{"guest_key": activeKey, "username": rand.Text(), "password": rand.Text()}, http.StatusOK, &converted)
	if converted.ID != active.ID || converted.Guest {
		t.Fatal("disabling new guest sessions prevented an existing guest from upgrading")
	}
}

func enableGuestFixture(options *APIOptions) { options.GuestAuthEnabled = true }

func guestTestKey() string {
	var key [32]byte
	rand.Read(key[:])
	return base64.RawURLEncoding.EncodeToString(key[:])
}

func startGuestFixture(t *testing.T, ctx context.Context, host *httptest.Server, key, name string) Session {
	t.Helper()
	input := map[string]string{"guest_key": key}
	if name != "" {
		input["display_name"] = name
	}
	var session Session
	guestTestRequest(t, ctx, host, http.MethodPost, guestFixtureLogin, "", input, http.StatusCreated, &session)
	if session.ID == "" || session.SessionID == "" || session.AccessToken == "" || session.RefreshToken == "" ||
		!session.Guest || session.Email != "" || session.Role != Player || session.Scope != "game" {
		t.Fatal("guest login did not issue a normal game session backed by a guest account")
	}
	return session
}

func guestTestHost(t *testing.T, store *Store, configure func(*APIOptions)) *httptest.Server {
	t.Helper()
	config := netcode.DefaultServerConfig(nil)
	config.RequireReservations = true
	network, err := netcode.NewServer(idleTransport{}, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = network.Close() })
	rooms, err := NewRooms(network, roomdirectory.Node{ID: rand.Text(), API: "http://127.0.0.1:8081", UDP: "127.0.0.1:7777"}, []Mode{useMatchPolicy("guest-fixture", MatchPolicy{})})
	if err != nil {
		t.Fatal(err)
	}
	options := APIOptions{
		Templates:   []CharacterTemplate{{Key: "guest-fixture", Name: "Guest fixture", Initial: json.RawMessage(`{"level":1}`)}},
		Collections: []StorageCollection{{Key: "guest-fixture-saves", ClientWritable: true}},
	}
	if configure != nil {
		configure(&options)
	}
	api, err := NewAPI(store, rooms, options)
	if err != nil {
		t.Fatal(err)
	}
	prepareTestPersistence(t, api)
	host := httptest.NewServer(api)
	t.Cleanup(host.Close)
	return host
}

func guestTestRequest(t *testing.T, ctx context.Context, host *httptest.Server, method, path, token string, body any, status int, response any) {
	t.Helper()
	var encoded []byte
	if body != nil {
		var err error
		encoded, err = json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
	}
	roomTestRequest(t, ctx, host, method, path, token, string(encoded), status, response)
}

func saveGuestFixture(t *testing.T, ctx context.Context, host *httptest.Server, store *Store, guest Session) (Character, StorageObject) {
	t.Helper()
	var character Character
	guestTestRequest(t, ctx, host, http.MethodPost, "/v1/characters", guest.AccessToken,
		map[string]string{"template": "guest-fixture", "name": "Guest fixture"}, http.StatusCreated, &character)
	if err := store.SaveCharacter(ctx, guest.ID, character.ID, character.Revision, json.RawMessage(`{"level":8}`)); err != nil {
		t.Fatal(err)
	}
	err := store.ApplyRoomReward(ctx, RoomReward{
		ID: rand.Text(), Source: "guest-test", Room: rand.Text(), Epoch: 1, Tick: 1, Mode: "guest-fixture",
		Characters: []string{character.ID}, Gold: 17, Item: ItemStack{Key: "guest-seed", Quantity: 3}, OccurredAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	var object StorageObject
	guestTestRequest(t, ctx, host, http.MethodPut, guestFixtureStorage, guest.AccessToken,
		map[string]json.RawMessage{"value": json.RawMessage(`{"stage":7}`)}, http.StatusOK, &object)
	if object.Owner != guest.ID || object.FormatVersion != 1 || object.Revision == "" {
		t.Fatalf("guest storage did not have stable ownership and a revision: %+v", object)
	}
	return character, object
}

func assertGuestFixture(t *testing.T, ctx context.Context, host *httptest.Server, session Session, character Character, object StorageObject) {
	t.Helper()
	var characters []Character
	guestTestRequest(t, ctx, host, http.MethodGet, "/v1/characters", session.AccessToken, nil, http.StatusOK, &characters)
	if len(characters) != 1 || characters[0].ID != character.ID || characters[0].Revision != character.Revision+1 ||
		characters[0].Save.FormatVersion != 1 {
		t.Fatalf("upgraded account lost its original character or revision: %+v", characters)
	}
	var progression struct{ Level int }
	if err := json.Unmarshal(characters[0].Save.Data, &progression); err != nil || progression.Level != 8 {
		t.Fatalf("upgraded character save changed: %+v, %v", progression, err)
	}
	var inventory Inventory
	guestTestRequest(t, ctx, host, http.MethodGet, "/v1/characters/"+character.ID+"/inventory", session.AccessToken, nil, http.StatusOK, &inventory)
	if inventory.Currencies[GoldCurrency] != 17 || len(inventory.Items) != 1 || inventory.Items[0] != (ItemStack{Key: "guest-seed", Quantity: 3}) {
		t.Fatalf("upgraded character lost the original reward: %+v", inventory)
	}
	var stored StorageObject
	guestTestRequest(t, ctx, host, http.MethodGet, guestFixtureStorage, session.AccessToken, nil, http.StatusOK, &stored)
	if stored.Owner != session.ID || stored.Revision != object.Revision || stored.FormatVersion != object.FormatVersion ||
		string(stored.Value) != string(object.Value) {
		t.Fatalf("upgraded account's storage changed: %+v vs %+v", stored, object)
	}
}
