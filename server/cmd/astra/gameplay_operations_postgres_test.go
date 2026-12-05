//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package main

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresGameOperationsReadEffectiveRules(t *testing.T) {
	dsn := os.Getenv("ASTRA_TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("use server/scripts/test_postgresql.py for an isolated PostgreSQL instance")
	}
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	store, err := backend.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := game.RegisterFarmConfig(ctx, store.Configs); err != nil {
		t.Fatal(err)
	}
	username, password := strings.ToLower(rand.Text()), rand.Text()
	if _, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Operation fixture", Password: password}, backend.Player); err != nil {
		t.Fatal(err)
	}
	session, err := store.Login(ctx, username, password)
	if err != nil {
		t.Fatal(err)
	}
	service := game.NewService(store, store.Configs, map[string]*exploration.Layout{
		"overland": {Key: "overland", Name: "Overland"},
		"vault":    {Key: "vault", Name: "Vault", Parent: "overland"},
	}, game.GrowthRules{}, roles.TemplateCatalog{}, game.PlayerStart{})
	scrapeToken := rand.Text() + rand.Text()
	newHost := func(farmEnabled bool) *httptest.Server {
		var metrics backend.ApplicationMetrics
		operations, err := gameplayOperations(service, farmEnabled, &metrics)
		if err != nil {
			t.Fatal(err)
		}
		api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{
			Templates:  []backend.CharacterTemplate{{Key: "fixture", Name: "Fixture", Initial: []byte(`{}`)}},
			Operations: operations, MetricsScrapeToken: scrapeToken, ApplicationMetrics: &metrics,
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
	var rules game.FarmHarvestRules
	request(host, "farm.harvest-reward", 200, &rules)
	if rules.TurnipQuantity != 1 {
		t.Fatalf("default harvest rules: %+v", rules)
	}
	var maps []game.ExpeditionMapSummary
	request(host, "expedition.maps", 200, &maps)
	if len(maps) != 1 || maps[0].Key != "overland" {
		t.Fatalf("open map list: %+v", maps)
	}
	request(newHost(false), "farm.harvest-reward", 404, nil)
	metricsRequest, err := http.NewRequestWithContext(ctx, http.MethodGet, host.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	metricsRequest.Header.Set("Authorization", "Bearer "+scrapeToken)
	response, err := host.Client().Do(metricsRequest)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK ||
		!strings.Contains(string(body), "astra_app_operation_reads_total{mode=\"farm\",operation=\"harvest_rules\"} 1\n") ||
		!strings.Contains(string(body), "astra_app_operation_reads_total{mode=\"expedition\",operation=\"map_list\"} 1\n") {
		t.Fatalf("the successful game operations were not counted independently: %v, status %d\n%s", err, response.StatusCode, body)
	}
}
