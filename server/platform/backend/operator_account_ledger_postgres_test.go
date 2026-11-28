package backend

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"
	"time"
)

func TestPostgresOperatorAccountLedgerAcrossHosts(t *testing.T) {
	first, second := testPostgresStore(t), testPostgresStore(t)
	ctx := t.Context()
	operator := roomTestSession(t, ctx, first, Operator, "operator")
	moderator := roomTestSession(t, ctx, second, Moderator, "operator")
	player := roomTestSession(t, ctx, first, Player, "game")
	other := roomTestSession(t, ctx, second, Player, "game")
	left := httptest.NewServer(newScoreboardHTTPTestAPI(t, first, "account-ledger-left", nil))
	defer left.Close()
	right := httptest.NewServer(newScoreboardHTTPTestAPI(t, second, "account-ledger-right", nil))
	defer right.Close()
	character := func(account, name string) Character {
		t.Helper()
		result, err := first.CreateCharacter(ctx, account, name, "idle", json.RawMessage(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	firstCharacter, secondCharacter := character(player.ID, "First ledger"), character(player.ID, "Second ledger")
	outside := character(other.ID, "Outside ledger")
	start := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	const preciseID = int64(9_007_199_254_740_993)
	for _, row := range []struct {
		id        int64
		character string
		at        time.Time
	}{{preciseID, firstCharacter.ID, start}, {preciseID + 1, secondCharacter.ID, start},
		{preciseID + 2, firstCharacter.ID, start.Add(time.Microsecond)}, {preciseID + 3, secondCharacter.ID, start.Add(-time.Second)},
		{preciseID + 4, outside.ID, start}} {
		if _, err := first.db.ExecContext(ctx, `INSERT INTO asset_ledger
			(id, character_id, source, receipt_id, wallet_delta_count, item_key, item_delta, created_at)
			VALUES ($1,$2,'battle',$1::bigint::text,1,'trial-token',-2,$3)`, row.id, row.character, row.at); err != nil {
			t.Fatal(err)
		}
		if _, err := first.db.ExecContext(ctx, `INSERT INTO asset_ledger_wallet_deltas (ledger_id,currency_key,delta) VALUES ($1,'gold',73)`, row.id); err != nil {
			t.Fatal(err)
		}
	}
	path := "/v1/admin/accounts/" + player.ID + "/ledger"
	filters := url.Values{"from": {start.Format(time.RFC3339Nano)}, "until": {start.Add(time.Microsecond).Format(time.RFC3339Nano)}, "limit": {"1"}}
	var page accountAssetLedgerPage
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusOK, &page)
	if len(page.Entries) != 1 || page.Entries[0].ID != uint64(preciseID+1) || page.Entries[0].CharacterID != secondCharacter.ID ||
		page.Entries[0].CharacterName != secondCharacter.Name || page.Entries[0].CurrencyDeltas["gold"] != 73 || page.Next == "" {
		t.Fatalf("wrong first account ledger page: %+v", page)
	}
	filters.Set("after", page.Next)
	var older accountAssetLedgerPage
	roomTestRequest(t, ctx, right, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusOK, &older)
	if len(older.Entries) != 1 || older.Entries[0].ID != uint64(preciseID) || older.Entries[0].CharacterID != firstCharacter.ID ||
		older.Entries[0].Item != (ItemStack{Key: "trial-token", Quantity: -2}) || older.Next != "" {
		t.Fatalf("wrong continuation: %+v", older)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/admin/accounts/"+other.ID+"/ledger?"+filters.Encode(), operator.AccessToken, "", http.StatusBadRequest, nil)
	filters.Del("from")
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusBadRequest, nil)
	filters.Del("after")
	filters.Set("from", start.Add(time.Nanosecond).Format(time.RFC3339Nano))
	roomTestRequest(t, ctx, left, http.MethodGet, path+"?"+filters.Encode(), operator.AccessToken, "", http.StatusOK, &older)
	if older.Entries == nil || len(older.Entries) != 0 {
		t.Fatalf("sub-microsecond lower bound included older rows: %+v", older)
	}
	roomTestRequest(t, ctx, left, http.MethodGet, path, operator.AccessToken, "", http.StatusOK, &older)
	ids := make([]uint64, 0, len(older.Entries))
	for _, row := range older.Entries {
		ids = append(ids, row.ID)
	}
	if !slices.Equal(ids, []uint64{uint64(preciseID + 2), uint64(preciseID + 1), uint64(preciseID), uint64(preciseID + 3)}) {
		t.Fatalf("unexpected account and date ordering: %v", ids)
	}
	roomTestRequest(t, ctx, right, http.MethodGet, path, moderator.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, path, player.AccessToken, "", http.StatusForbidden, nil)
	roomTestRequest(t, ctx, right, http.MethodGet, "/v1/admin/accounts/missing/ledger", operator.AccessToken, "", http.StatusNotFound, nil)
}
