package backend

import (
	"context"
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPostgresAccountProfileRechecksOriginalBearer(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	host := operatorTestHost(t, store, nil)
	api := host.Config.Handler.(*API)
	player := roomTestSession(t, ctx, store, Player, "game")
	actor, err := store.Authenticate(ctx, player.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	// Rotate after the route's initial authentication but before its write.
	current, err := store.Refresh(ctx, player.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	selfBody := `{"display_name":"Player profile","revision":"` + actor.ProfileRevision + `"}`
	request := func(path, token, body string) *http.Request {
		r := httptest.NewRequestWithContext(ctx, http.MethodPatch, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		return r
	}
	const selfPath = "/v1/accounts/me"
	if err := api.updateOwnAccountDisplayName(httptest.NewRecorder(), request(selfPath, player.AccessToken, selfBody), actor); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("superseded player bearer could mutate its profile: %v", err)
	}
	response := httptest.NewRecorder()
	api.ServeHTTP(response, request(selfPath, current.AccessToken, selfBody))
	if response.Code != http.StatusOK {
		t.Fatalf("old bearer advanced the profile revision or invalidated the new session: %d", response.Code)
	}

	actor, err = store.Authenticate(ctx, current.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	operatorIdentity, err := store.Authenticate(ctx, operator.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	operatorBody := `{"display_name":"Reviewed profile","revision":"` + actor.ProfileRevision + `","reason":"Review display name"}`
	key := rand.Text()
	command := func(token string) *http.Request {
		r := request("/v1/admin/accounts/"+player.ID+"/profile", token, operatorBody)
		r.SetPathValue("account", player.ID)
		r.Header.Set("Idempotency-Key", key)
		return r
	}
	original := httptest.NewRecorder()
	api.ServeHTTP(original, command(operator.AccessToken))
	if original.Code != http.StatusOK {
		t.Fatalf("operator did not create a profile receipt: %d", original.Code)
	}
	renewed, err := store.Refresh(ctx, operator.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.updateOperatorAccountDisplayName(httptest.NewRecorder(), command(operator.AccessToken), operatorIdentity); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("superseded operator bearer could retrieve a stored profile response: %v", err)
	}
	replayed := httptest.NewRecorder()
	api.ServeHTTP(replayed, command(renewed.AccessToken))
	if replayed.Code != http.StatusOK || replayed.Body.String() != original.Body.String() {
		t.Fatalf("operator receipt changed after rotating bearer: %d", replayed.Code)
	}
}
