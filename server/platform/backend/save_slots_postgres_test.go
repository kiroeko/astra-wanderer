package backend

import (
	"encoding/json"
	"errors"
	"github.com/kiroeko/astra-wanderer/server/platform/services/storage"
	"net/http"
	"strings"
	"testing"
)

func TestPostgresSaveSlotsAcrossHosts(t *testing.T) {
	first, second, ctx := testPostgresStore(t), testPostgresStore(t), t.Context()
	owner := roomTestSession(t, ctx, first, Player, "game")
	other := roomTestSession(t, ctx, first, Player, "game")
	one, two := operatorStorageWriteTestHost(t, first, operatorStorageFixtureCollection()),
		operatorStorageWriteTestHost(t, second, operatorStorageFixtureCollection())
	const directory = "/v1/save-slots"
	const path = directory + "/62"
	send := func(host *API, token, method, path, body string) (int, string) {
		response := operatorStorageWriteTestRequest(ctx, host, token, method, path, "", body)
		return response.Code, response.Body.String()
	}
	wantStatus := func(host *API, token, method, path, body string, want int) string {
		t.Helper()
		status, response := send(host, token, method, path, body)
		if status != want {
			t.Fatalf("%s %s: %d, want %d (%s)", method, path, status, want, response)
		}
		return response
	}
	wantStatus(one, "", http.MethodGet, directory, "", 401)
	if empty := wantStatus(two, owner.AccessToken, http.MethodGet, directory, "", 200); strings.TrimSpace(empty) != `{"slots":[]}` {
		t.Fatalf("empty directory: %s", empty)
	}
	for _, invalid := range []string{"-1", "+1", "01", "64", "9223372036854775808", "a"} {
		wantStatus(one, owner.AccessToken, http.MethodGet, directory+"/"+invalid, "", 400)
	}
	wantStatus(one, owner.AccessToken, http.MethodPut, path, `{}`, 400)
	wantStatus(one, owner.AccessToken, http.MethodPut, path, `{"value":`+strings.Repeat(" ", 32<<10)+`true}`, 400)
	tooDeep := strings.Repeat("[", storage.MaxSaveSlotDepth+1) + "null" + strings.Repeat("]", storage.MaxSaveSlotDepth+1)
	wantStatus(one, owner.AccessToken, http.MethodPut, path, `{"value":`+tooDeep+`}`, 400)
	wantStatus(two, other.AccessToken, http.MethodGet, path+"?owner_id="+owner.ID, "", 400)
	wantStatus(two, other.AccessToken, http.MethodGet, path, "", 404)

	type outcome struct {
		slot SaveSlot
		err  error
	}
	race := func(revision string) SaveSlot {
		t.Helper()
		start, results := make(chan struct{}), make(chan outcome, 2)
		for _, store := range []*Store{first, second} {
			go func() {
				<-start
				slot, err := store.PutSaveSlot(ctx, owner.ID, 62, revision, json.RawMessage(`[null,18446744073709551615,1e100000]`))
				results <- outcome{slot, err}
			}()
		}
		close(start)
		winner, loser := <-results, <-results
		if winner.err != nil {
			winner, loser = loser, winner
		}
		if winner.err != nil || !errors.Is(loser.err, ErrConflict) {
			t.Fatalf("expected one mutation across hosts: %v, %v", winner.err, loser.err)
		}
		if string(winner.slot.Value) != `[null,18446744073709551615,1e100000]` || winner.slot.UpdatedAt.IsZero() {
			t.Fatalf("payload or timestamp changed: %+v", winner.slot)
		}
		return winner.slot
	}
	created := race("")
	updated := race(created.Revision)
	if updated.Revision == created.Revision || updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("successful replacement did not advance slot metadata: %+v then %+v", created, updated)
	}
	wantStatus(one, owner.AccessToken, http.MethodDelete, path+"?revision="+created.Revision, "", 409)
	wantStatus(one, owner.AccessToken, http.MethodDelete, path+"?revision="+updated.Revision+"&revision="+updated.Revision, "", 400)
	wantStatus(one, owner.AccessToken, http.MethodDelete, path+"?revision="+updated.Revision, "", 204)
	recreated := race("")
	wantStatus(two, owner.AccessToken, http.MethodDelete, path+"?revision="+updated.Revision, "", 409)
	if recreated.Revision == updated.Revision {
		t.Fatal("recreating the slot reused the old revision")
	}
	wide := "\"" + strings.Repeat("<", storage.MaxSaveSlotBytes-2) + "\""
	if _, err := first.PutSaveSlot(ctx, owner.ID, 2, "", json.RawMessage(wide)); err != nil {
		t.Fatalf("exact payload limit: %v", err)
	}
	raw := wantStatus(two, owner.AccessToken, http.MethodGet, directory+"/2", "", 200)
	if !strings.Contains(raw, wide) {
		t.Fatal("slot read increased the original payload size")
	}
	if _, err := second.PutSaveSlot(ctx, owner.ID, 63, "", json.RawMessage(wide[:len(wide)-1]+"<\"")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized value: %v", err)
	}
	summary := wantStatus(one, owner.AccessToken, http.MethodGet, directory, "", 200)
	var slots struct {
		Slots []SaveSlotMetadata `json:"slots"`
	}
	if err := json.Unmarshal([]byte(summary), &slots); err != nil || len(slots.Slots) != 2 ||
		slots.Slots[0].Slot != 2 || slots.Slots[1].Slot != 62 || strings.Contains(summary, `"value"`) {
		t.Fatalf("directory must sort by slot and return only metadata: %s (%v)", summary, err)
	}
	wantStatus(two, other.AccessToken, http.MethodPut, path, `{"value":null}`, 200)
	if value, err := first.ReadSaveSlot(ctx, owner.ID, 62); err != nil || value.Revision != recreated.Revision {
		t.Fatalf("another account changed the existing slot: %+v, %v", value, err)
	}
}
