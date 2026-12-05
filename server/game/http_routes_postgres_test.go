package game

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresGameRouteGroupsAuthenticateBeforeDispatch(t *testing.T) {
	store := testStore(t)
	ctx := t.Context()
	username, password := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Route fixture", Password: password}, backend.Player); err != nil {
		t.Fatal(err)
	}
	session, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: []backend.CharacterTemplate{
		{Key: "fixture", Name: "Fixture", Initial: json.RawMessage(`{}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store}
	service.RegisterRoutes(api)
	for _, test := range []struct {
		name, method, path, token string
		status                    int
	}{
		{"room action requires login", http.MethodPost, "/v1/rooms/room/farm/1", "", http.StatusUnauthorized},
		{"room action reaches the handler", http.MethodPost, "/v1/rooms/room/farm/1", session.AccessToken, http.StatusBadRequest},
		{"portal requires login", http.MethodPost, "/v1/rooms/room/portals/door", "", http.StatusUnauthorized},
		{"portal reaches the handler", http.MethodPost, "/v1/rooms/room/portals/door", session.AccessToken, http.StatusBadRequest},
		{"growth requires login", http.MethodPost, "/v1/characters/actor/growth/equipment", "", http.StatusUnauthorized},
		{"collision uses public policy", http.MethodGet, "/v1/exploration/maps/map/1/collision/0/0/0", "", http.StatusNotFound},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequestWithContext(t.Context(), test.method, test.path, strings.NewReader(`{`))
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response := httptest.NewRecorder()
			api.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("got status %d, want %d: %s", response.Code, test.status, response.Body)
			}
		})
	}
}
