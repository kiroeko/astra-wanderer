package game

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
)

func TestPostgresGameOperationsReadEffectiveRules(t *testing.T) {
	store := testStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if err := RegisterFarmConfig(ctx, store); err != nil {
		t.Fatal(err)
	}
	email, password := strings.ToLower(rand.Text())+"@example.test", rand.Text()
	if _, err := store.CreateAccount(ctx, email, "Operation fixture", password, backend.Player); err != nil {
		t.Fatal(err)
	}
	session, err := store.Login(ctx, email, password)
	if err != nil {
		t.Fatal(err)
	}
	service := &Service{Store: store, Layouts: map[string]*exploration.Layout{
		"overland": {Key: "overland", Name: "Overland"},
		"vault":    {Key: "vault", Name: "Vault", Parent: "overland"},
	}}
	newHost := func(farmEnabled bool) *httptest.Server {
		api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{
			Templates:  []backend.CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: []byte(`{}`)}},
			Operations: service.Operations(farmEnabled),
		})
		if err != nil {
			t.Fatal(err)
		}
		host := httptest.NewServer(api)
		t.Cleanup(host.Close)
		return host
	}
	host := newHost(true)
	request := func(host *httptest.Server, id string, status int, output any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, host.URL+"/v1/rpc/"+id, strings.NewReader(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+session.AccessToken)
		req.Header.Set("Content-Type", "application/json")
		response, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			body, _ := io.ReadAll(response.Body)
			t.Fatalf("%s returned %d want %d: %s", id, response.StatusCode, status, body)
		}
		if output != nil {
			if err := json.NewDecoder(response.Body).Decode(output); err != nil {
				t.Fatal(err)
			}
		}
	}
	var rules farmHarvestRules
	request(host, "farm.harvest-reward", 200, &rules)
	if rules.TurnipQuantity != 1 {
		t.Fatalf("default harvest rules: %+v", rules)
	}
	var maps []expeditionMapSummary
	request(host, "expedition.maps", 200, &maps)
	if len(maps) != 1 || maps[0].Key != "overland" {
		t.Fatalf("open map list: %+v", maps)
	}
	request(newHost(false), "farm.harvest-reward", 404, nil)
}
