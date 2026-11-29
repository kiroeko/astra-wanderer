package backend

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresOperatorModeWinsAcrossHosts(t *testing.T) {
	store := testPostgresStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	mode, otherMode := "wins-"+rand.Text(), "wins-"+rand.Text()
	roomMode := func(key string) Mode {
		return Mode{Key: key, Ranked: true, Options: netcode.RoomOptions{
			Config: netcode.DefaultRoomConfig(), NewWorld: func([]byte) (netcode.World, error) { return idleWorld{}, nil },
		}}
	}
	_, _, entry, worker := roomTestHostsWithWorker(t, ctx, store, roomMode(mode), roomMode(otherMode))
	admin := roomTestSession(t, ctx, store, Admin, "operator")
	operator := roomTestSession(t, ctx, store, Operator, "operator")
	player := roomTestSession(t, ctx, store, Player, "game")
	templateKey := "mode-wins-" + rand.Text()
	permissionTemplate, err := json.Marshal(staff.Template{Key: templateKey, Name: "Win board reader", Permissions: []string{"rankings.read"}})
	if err != nil {
		t.Fatal(err)
	}
	roomTestRequest(t, ctx, entry, http.MethodPost, "/v1/admin/acl/templates", admin.AccessToken, string(permissionTemplate), http.StatusCreated, nil)
	roomTestRequest(t, ctx, worker, http.MethodPatch, "/v1/admin/accounts/"+operator.ID+"/access", admin.AccessToken,
		fmt.Sprintf(`{"previous":"","template":%q}`, templateKey), http.StatusNoContent, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, "/v1/admin/seasons/"+mode, operator.AccessToken, "", http.StatusForbidden, nil)

	var characters []Character
	for _, name := range []string{"Alpha", "Bravo", "Charlie", "Waiting"} {
		created, err := store.CreateCharacter(ctx, player.ID, name, "fixture", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		characters = append(characters, created)
	}
	first, second, lower, waiting := characters[0], characters[1], characters[2], characters[3]
	if first.ID > second.ID {
		first, second = second, first
	}

	if _, err := store.db.ExecContext(ctx, `INSERT INTO ranked_modes (mode_key) VALUES ($1), ($2)`, mode, otherMode); err != nil {
		t.Fatal(err)
	}
	const totalSeasons = 56
	if _, err := store.db.ExecContext(ctx, `INSERT INTO seasons (id, mode_key, name, starts_at, ends_at)
		SELECT $1 || '-' || lpad(i::text, 3, '0'), $1, 'Historical season',
			TIMESTAMPTZ '2020-01-01 00:00Z' + (i * INTERVAL '2 days'), TIMESTAMPTZ '2020-01-02 00:00Z' + (i * INTERVAL '2 days')
		FROM generate_series(1, $2::integer) AS series(i)`, mode, totalSeasons); err != nil {
		t.Fatal(err)
	}
	const high = "18446744073709551615"
	seasonID := mode + "-001"
	if _, err := store.db.ExecContext(ctx, `INSERT INTO leaderboard_scores (mode_key, season_id, character_id, wins)
		VALUES ($1, '', $2, 18446744073709551615), ($1, '', $3, 18446744073709551615),
			($1, '', $4, 9007199254740993), ($1, $5, $4, 7), ($1, $5, $2, 4)`, mode, first.ID, second.ID, lower.ID, seasonID); err != nil {
		t.Fatal(err)
	}

	base := "/v1/admin/rankings/modes/"
	wins, seasons := base+mode+"/wins", base+mode+"/seasons"
	roomTestRequest(t, ctx, entry, http.MethodGet, wins, player.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, base+"listing/wins", operator.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, base+"missing-mode/seasons", operator.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, entry, http.MethodGet, wins+"?limit=0", operator.AccessToken, "", http.StatusBadRequest, nil)

	var seasonPage1, seasonPage2 operatorModeSeasonPage
	roomTestRequest(t, ctx, entry, http.MethodGet, seasons+"?limit=32", operator.AccessToken, "", http.StatusOK, &seasonPage1)
	if len(seasonPage1.Seasons) != 32 || seasonPage1.NextCursor == "" {
		t.Fatalf("expected a first season page and continuation: %+v", seasonPage1)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, seasons+"?limit=32&after="+seasonPage1.NextCursor, operator.AccessToken, "", http.StatusOK, &seasonPage2)
	allSeasons := slices.Concat(seasonPage1.Seasons, seasonPage2.Seasons)
	if len(allSeasons) != totalSeasons || seasonPage2.NextCursor != "" {
		t.Fatalf("season history stopped at the default or repeated rows: %d, next %q", len(allSeasons), seasonPage2.NextCursor)
	}
	for i, season := range allSeasons {
		if season.Mode != mode || season.ID != fmt.Sprintf("%s-%03d", mode, totalSeasons-i) || !season.StartsAt.Before(season.EndsAt) {
			t.Fatalf("unexpected season at position %d: %+v", i, season)
		}
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, base+otherMode+"/seasons?after="+seasonPage1.NextCursor, operator.AccessToken, "", http.StatusBadRequest, nil)

	var page1, page2 operatorModeWinPage
	roomTestRequest(t, ctx, entry, http.MethodGet, wins+"?limit=1", operator.AccessToken, "", http.StatusOK, &page1)
	if !slices.Equal(page1.Entries, []operatorModeWin{{Character: first.ID, Name: first.Name, Wins: high, Rank: 1}}) || page1.NextCursor == "" {
		t.Fatalf("incorrect leading entry or maximum integer: %+v", page1)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, wins+"?after="+page1.NextCursor, operator.AccessToken, "", http.StatusOK, &page2)
	if !slices.Equal(page2.Entries, []operatorModeWin{
		{Character: second.ID, Name: second.Name, Wins: high, Rank: 2},
		{Character: lower.ID, Name: lower.Name, Wins: "9007199254740993", Rank: 3},
	}) || page2.NextCursor != "" {
		t.Fatalf("incorrect continuation through tied uint64 totals: %+v", page2)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, wins+"?season="+seasonID+"&after="+page1.NextCursor, operator.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, base+otherMode+"/wins?after="+page1.NextCursor, operator.AccessToken, "", http.StatusBadRequest, nil)
	roomTestRequest(t, ctx, worker, http.MethodGet, wins+"?character_id="+second.ID+"&after="+page1.NextCursor, operator.AccessToken, "", http.StatusBadRequest, nil)

	var exact, seasonal, missing operatorModeWinPage
	roomTestRequest(t, ctx, worker, http.MethodGet, wins+"?character_id="+second.ID, operator.AccessToken, "", http.StatusOK, &exact)
	if !slices.Equal(exact.Entries, page2.Entries[:1]) || exact.NextCursor != "" {
		t.Fatalf("exact lookup lost absolute rank: %+v", exact)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, wins+"?season="+seasonID+"&character_id="+first.ID, operator.AccessToken, "", http.StatusOK, &seasonal)
	if !slices.Equal(seasonal.Entries, []operatorModeWin{{Character: first.ID, Name: first.Name, Wins: "4", Rank: 2}}) {
		t.Fatalf("old-season lookup returned lifetime scores: %+v", seasonal)
	}
	roomTestRequest(t, ctx, entry, http.MethodGet, wins+"?character_id="+waiting.ID, operator.AccessToken, "", http.StatusOK, &missing)
	if missing.Entries == nil || len(missing.Entries) != 0 || missing.NextCursor != "" {
		t.Fatalf("character without a score should have an empty page: %+v", missing)
	}
	roomTestRequest(t, ctx, worker, http.MethodGet, base+otherMode+"/wins?season="+seasonID+"&character_id="+first.ID, operator.AccessToken, "", http.StatusNotFound, nil)
}
