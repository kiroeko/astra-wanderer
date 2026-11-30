package backend

import (
	"crypto/rand"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	app "github.com/kiroeko/astra-wanderer/server/platform/application/scoreboards"
	scoreboardhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/competition/scoreboards"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresScoreboardsMountWithoutAstraAssembly(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx := t.Context()
	player, character := roomTestPlayer(t, ctx, fixture)
	admin := roomTestSession(t, ctx, fixture, Admin, "operator")
	db := fixture.DB()
	authenticate := func(r *http.Request) (identity.Identity, error) {
		token, found := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !found {
			return identity.Identity{}, identity.ErrUnauthorized
		}
		return identity.Authenticate(r.Context(), db, token)
	}
	players, operators := http.NewServeMux(), http.NewServeMux()
	scoreboardhttp.RegisterScoreboardRoutes(players, scoreboardhttp.RequirePlayer(func(r *http.Request) error {
		user, err := authenticate(r)
		if err == nil && user.Scope != "game" {
			return identity.ErrForbidden
		}
		return err
	}), app.NewQueries(scoreboards.New(db)))
	scoreboardhttp.RegisterOperatorScoreboardRoutes(operators, scoreboardhttp.RequireOperator(func(r *http.Request, permission string) (identity.Identity, error) {
		user, err := authenticate(r)
		if err != nil {
			return identity.Identity{}, err
		}
		return user, staff.Authorize(r.Context(), db, user, permission)
	}), app.NewModeration(db))
	playerHTTP := httptest.NewServer(players)
	t.Cleanup(playerHTTP.Close)
	operatorHTTP := httptest.NewServer(operators)
	t.Cleanup(operatorHTTP.Close)
	const public, adminPath = "/v1/scoreboards", "/v1/admin/scoreboards"
	roomTestRequest(t, ctx, playerHTTP, http.MethodGet, public, "", "", http.StatusUnauthorized, nil)
	roomTestRequest(t, ctx, playerHTTP, http.MethodGet, adminPath, admin.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, playerHTTP, http.MethodGet, "/v1/rooms", player.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, operatorHTTP, http.MethodGet, public, player.AccessToken, "", http.StatusNotFound, nil)
	roomTestRequest(t, ctx, operatorHTTP, http.MethodGet, adminPath, player.AccessToken, "", http.StatusForbidden, nil)

	boardKey, requestKey := "standalone-"+rand.Text(), rand.Text()
	input := `{"key":"` + boardKey + `","name":"Standalone","reason":"Verify modular assembly"}`
	var board, replay scoreboards.Board
	accountSecurityRequest(t, ctx, operatorHTTP, admin.AccessToken, http.MethodPost, adminPath, requestKey, input, http.StatusOK, &board)
	accountSecurityRequest(t, ctx, operatorHTTP, admin.AccessToken, http.MethodPost, adminPath, requestKey, input, http.StatusOK, &replay)
	if board != replay {
		t.Fatalf("operator retry lost its receipt: %+v / %+v", board, replay)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO wallets (character_id, currency_key, balance) VALUES ($1, 'gold', $2)`,
		character.ID, maxWalletBalance); err != nil {
		t.Fatal(err)
	}
	scoreKey := rand.Text()
	result := app.CharacterResult{BoardID: board.ID, CharacterID: character.ID, RequestKey: scoreKey,
		Score: 100, Secondary: 7, Credits: goldWalletDelta(1), Item: ItemStack{Key: "medal", Quantity: 1}}
	settle := func(input app.CharacterResult) (scoreboards.Submission, error) {
		return app.SettleCharacterResult(ctx, db, GoldCurrency, input)
	}
	if _, err := settle(result); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected payout to fail after rank write: %v", err)
	}
	var receipts int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM scoreboard_requests WHERE board_id = $1 AND request_key = $2`, board.ID, scoreKey).
		Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("rolled-back rank left a receipt: %d, %v", receipts, err)
	}
	var page scoreboards.Page
	roomTestRequest(t, ctx, playerHTTP, http.MethodGet, public+"/"+boardKey, player.AccessToken, "", http.StatusOK, &page)
	if len(page.Entries) != 0 {
		t.Fatalf("rolled-back rank visible: %+v", page.Entries)
	}
	if _, err := db.ExecContext(ctx, `UPDATE wallets SET balance = balance - 1 WHERE character_id = $1 AND currency_key = 'gold'`, character.ID); err != nil {
		t.Fatal(err)
	}
	one, err := settle(result)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := settle(result); err != nil || again != one {
		t.Fatalf("settlement retry changed its receipt: %+v / %+v (%v)", one, again, err)
	}
	changed := result
	changed.Item.Quantity = 2
	if _, err := settle(changed); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("settlement accepted different reward terms on replay: %v", err)
	}
	if _, err := scoreboards.New(db).Submit(ctx, board.ID, character.ID, scoreKey, 100, 7); !errors.Is(err, scoreboards.ErrConflict) {
		t.Fatalf("score-only command reused the settlement receipt: %v", err)
	}
	lookup := `{"participant_ids":["` + character.ID + `"]}`
	roomTestRequest(t, ctx, playerHTTP, http.MethodPost, public+"/"+boardKey+"/lookup", player.AccessToken, lookup, http.StatusOK, &page)
	if len(page.Entries) != 1 || page.Entries[0].Score != 100 {
		t.Fatalf("standalone lookup lost submitted score: %+v", page.Entries)
	}
	var audited, medals, rewards int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM audit_log WHERE action = 'create_scoreboard' AND target = $1),
		(SELECT quantity FROM item_stacks WHERE character_id = $2 AND item_key = 'medal'),
		(SELECT count(*) FROM asset_ledger WHERE character_id = $2 AND source = 'scoreboard')`, boardKey, character.ID).
		Scan(&audited, &medals, &rewards); err != nil || audited != 1 || medals != 1 || rewards != 1 {
		t.Fatalf("expected one audit, one medal and one award ledger entry: %d, %d, %d (%v)", audited, medals, rewards, err)
	}
}
