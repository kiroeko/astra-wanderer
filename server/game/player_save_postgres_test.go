package game

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
)

func TestPostgresTrialAccountAccess(t *testing.T) {
	store := testStore(t)
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "starter", Name: "Hero", Initial: json.RawMessage(`{"level":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	start, err := NewPlayerStart(templates, "starter", layouts[0])
	if err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{
		Templates: templates.Public(), InitializePlayer: start.Initialize, DisableGuestAccounts: true,
		DisableAccountSaveSlots: true, DisableCharacterCreation: true, DisableRegistration: true, DisableSelfDeletion: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	(&Service{Store: store, quests: start.quests}).registerPlayerSave(api)
	adminUser, adminPassword := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(t.Context(), identity.PasswordRegistration{
		Username: adminUser, Password: adminPassword, DisplayName: "Trial operator",
	}, backend.Admin); err != nil {
		t.Fatal(err)
	}
	admin, err := identity.LoginPasswordOnlyOperator(t.Context(), store.DB(), credentials.NewPasswords(), adminUser, adminPassword)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, token string, body any, want int, dest any) {
		t.Helper()
		data, _ := json.Marshal(body)
		req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", rand.Text())
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, out.Code, want, out.Body)
		}
		if dest != nil {
			if err := json.NewDecoder(out.Body).Decode(dest); err != nil {
				t.Fatal(err)
			}
		}
	}
	player := map[string]string{
		"username": strings.ToLower(rand.Text()), "password": rand.Text(), "display_name": "Trial player",
	}
	call(http.MethodPost, "/v1/accounts", "", player, http.StatusNotFound, nil)
	player["reason"] = "Open first trial account"
	call(http.MethodPost, "/v1/admin/accounts", "", player, http.StatusUnauthorized, nil)
	call(http.MethodPost, "/v1/admin/accounts", admin.AccessToken, player, http.StatusCreated, nil)
	var session backend.Session
	call(http.MethodPost, "/v1/sessions", "", map[string]string{
		"username": player["username"], "password": player["password"],
	}, http.StatusCreated, &session)
	var save PlayerSave
	call(http.MethodGet, "/v1/player-save", session.AccessToken, nil, http.StatusOK, &save)
	if save.ProtagonistID == "" || save.RequiredQuest == nil || save.RequiredQuest.Status != "entered" {
		t.Fatalf("operator did not create the playable save: %+v", save)
	}
	call(http.MethodPost, "/v1/characters", session.AccessToken, nil, http.StatusMethodNotAllowed, nil)
	var roster []backend.Character
	call(http.MethodGet, "/v1/characters", session.AccessToken, nil, http.StatusOK, &roster)
	if len(roster) != 1 || roster[0].ID != save.ProtagonistID {
		t.Fatalf("initialization did not create exactly one protagonist: %+v", roster)
	}
	call(http.MethodDelete, "/v1/accounts/me", session.AccessToken, nil, http.StatusMethodNotAllowed, nil)
	call(http.MethodPost, "/v1/account-deletions/current/cancel", "", nil, http.StatusNotFound, nil)
}

func TestPostgresRegistrationCreatesOneIndependentPlayerSave(t *testing.T) {
	store := testStore(t)
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "starter", Name: "Hero", Initial: json.RawMessage(`{"level":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	start, err := NewPlayerStart(templates, "starter", layouts[0])
	if err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{
		Templates: templates.Public(), InitializePlayer: start.Initialize, DisableGuestAccounts: true, DisableAccountSaveSlots: true,
		ExportGameData: ExportAccountData,
	})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store, quests: start.quests}
	service.registerPlayerSave(api)
	service.registerQuests(api)
	request := func(method, path, token string, body any) *httptest.ResponseRecorder {
		data, _ := json.Marshal(body)
		req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(data))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+token)
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		return out
	}
	decode := func(response *httptest.ResponseRecorder, status int, output any) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("expected HTTP %d, got %d: %s", status, response.Code, response.Body)
		}
		if output != nil {
			if err := json.NewDecoder(response.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
	}
	username, password := strings.ToLower(rand.Text()), rand.Text()
	register := func(name string) *httptest.ResponseRecorder {
		return request(http.MethodPost, "/v1/accounts", "", map[string]string{
			"username": name, "password": password, "display_name": "Astra pilot",
		})
	}
	responses := make(chan *httptest.ResponseRecorder, 2)
	for _, name := range []string{username, strings.ToUpper(username)} {
		go func() { responses <- register(name) }()
	}
	first, second := <-responses, <-responses
	if first.Code == http.StatusConflict {
		first, second = second, first
	}
	var account backend.Account
	var duplicate struct{ Code string }
	decode(first, http.StatusCreated, &account)
	decode(second, http.StatusConflict, &duplicate)
	if duplicate.Code != "username_taken" {
		t.Fatalf("expected a unique username conflict, got %q", duplicate.Code)
	}
	login := func(name string) backend.Session {
		t.Helper()
		var session backend.Session
		decode(request(http.MethodPost, "/v1/sessions", "", map[string]string{"username": name, "password": password}), http.StatusCreated, &session)
		return session
	}
	session := login(username)
	otherName := rand.Text()
	decode(register(otherName), http.StatusCreated, nil)
	peer := login(otherName)
	read := func(session backend.Session) PlayerSave {
		t.Helper()
		var save PlayerSave
		decode(request(http.MethodGet, "/v1/player-save", session.AccessToken, nil), http.StatusOK, &save)
		return save
	}
	save, other := read(session), read(peer)
	if session.ID != account.ID || save.WorldID == other.WorldID || save.ProtagonistID == other.ProtagonistID ||
		save.WorldLevel != 1 || save.Position != start.Definition().Position || save.RequiredQuest == nil ||
		save.RequiredQuest.Kind != "main" || save.RequiredQuest.Status != "entered" || save.RequiredQuest.Current.Key != "opening" {
		t.Fatalf("incorrect starting saves: owner=%+v peer=%+v", save, other)
	}
	var roster []backend.Character
	decode(request(http.MethodGet, "/v1/characters", session.AccessToken, nil), http.StatusOK, &roster)
	if len(roster) != 1 || roster[0].ID != save.ProtagonistID || roster[0].Template != start.Definition().Template {
		t.Fatalf("incorrect starting roster: %+v", roster)
	}
	decode(request(http.MethodDelete, "/v1/quests/"+save.RequiredQuest.Key, session.AccessToken, nil), http.StatusForbidden, nil)
	if latest := read(peer); !reflect.DeepEqual(latest, other) {
		t.Fatalf("one player's quest command changed another save: %+v", latest)
	}
	for _, path := range []string{"/v1/save-slots", "/v1/admin/accounts/" + account.ID + "/save-slots", "/v1/sessions/guest"} {
		method := http.MethodGet
		if strings.HasSuffix(path, "/guest") {
			method = http.MethodPost
		}
		decode(request(method, path, session.AccessToken, nil), http.StatusNotFound, nil)
	}
	archive := request(http.MethodPost, "/v1/accounts/me/export", session.AccessToken, map[string]string{"password": password})
	if archive.Code != http.StatusOK {
		t.Fatalf("export the player save: HTTP %d %s", archive.Code, archive.Body)
	}
	var data struct {
		GameData  accountGameExport `json:"game_data"`
		SaveSlots json.RawMessage   `json:"save_slots"`
	}
	if err := json.Unmarshal(archive.Body.Bytes(), &data); err != nil || data.SaveSlots != nil || data.GameData.PlayerSave == nil ||
		len(data.GameData.PlayerSave.Quests) != 1 || !data.GameData.PlayerSave.Quests[0].Entered || data.GameData.PlayerSave.ProtagonistID != save.ProtagonistID {
		t.Fatalf("export did not contain the one player save: %v", err)
	}
}
