package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/application/trading"
	economyhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/economy"
	tradinghttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/trading"
	"github.com/kiroeko/astra-wanderer/server/platform/schema"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/trades"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/deletion"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/staff"
)

func TestPostgresStandaloneInventoryAndTrading(t *testing.T) {
	fixture := testPostgresSelectedStore(t, "ASTRA_TRADE_TEST_POSTGRES_DSN", identity.SchemaV1(), deletion.SchemaV1(), staff.SchemaV1(),
		schema.PrimitivesV1(), characters.SchemaV1(), assets.SchemaV1(), trades.SchemaV1())
	ctx, db := t.Context(), fixture.DB()
	seller, sellerCharacter := roomTestPlayer(t, ctx, fixture)
	buyer, buyerCharacter := roomTestPlayer(t, ctx, fixture)
	operator := roomTestSession(t, ctx, fixture, Admin, "operator")
	queries, err := economyapp.NewQueries(db)
	if err != nil {
		t.Fatal(err)
	}
	market, err := trading.New(db, GoldCurrency, trading.Effects{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := InTx(ctx, fixture, func(tx *sql.Tx) (struct{}, error) {
		if err := assets.CreditReward(ctx, tx, sellerCharacter.ID, GoldCurrency,
			"fixture", rand.Text(), nil, assets.ItemStack{Key: "medal", Quantity: 1}); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, assets.CreditReward(ctx, tx, buyerCharacter.ID, GoldCurrency,
			"fixture", rand.Text(), assets.WalletAmounts{GoldCurrency: 20}, assets.ItemStack{})
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	players, operators := standalonePolicies(t, db, mux)
	if err := economyhttp.RegisterInventory(players, queries.Inventory); err != nil {
		t.Fatal(err)
	}
	if err := tradinghttp.RegisterPlayer(players, market); err != nil {
		t.Fatal(err)
	}
	administration, err := economyapp.NewAdministration(db, GoldCurrency, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := economyhttp.RegisterOperatorLedger(operators, administration); err != nil {
		t.Fatal(err)
	}
	host := httptest.NewServer(mux)
	defer host.Close()
	sellerPath := "/v1/characters/" + sellerCharacter.ID
	buyerPath := "/v1/characters/" + buyerCharacter.ID
	roomTestRequest(t, ctx, host, "GET", sellerPath+"/inventory", buyer.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", sellerPath+"/rewards", seller.AccessToken, "", 404, nil)
	roomTestRequest(t, ctx, host, "GET", "/v1/rooms", seller.AccessToken, "", 404, nil)
	var offer TradeOffer
	input := `{"buyer_id":"` + buyerCharacter.ID + `","item":{"key":"medal","quantity":1},"price":5}`
	roomTestRequest(t, ctx, host, "POST", sellerPath+"/trades", seller.AccessToken, input, 201, &offer, rand.Text())
	path := "/v1/trades/" + offer.ID + "/accept"
	roomTestRequest(t, ctx, host, "POST", path, seller.AccessToken, "", 403, nil)
	for range 2 {
		roomTestRequest(t, ctx, host, "POST", path, buyer.AccessToken, "", 200, &offer)
	}
	var bag Inventory
	roomTestRequest(t, ctx, host, "GET", buyerPath+"/inventory", buyer.AccessToken, "", 200, &bag)
	if offer.Status != "accepted" || bag.Currencies[GoldCurrency] != 15 ||
		len(bag.Items) != 1 || bag.Items[0] != (assets.ItemStack{Key: "medal", Quantity: 1}) {
		t.Fatalf("unexpected exchange result: %+v %+v", offer, bag)
	}
	grant := "/v1/admin/characters/" + buyerCharacter.ID + "/grants"
	grantKey := rand.Text()
	const award = `{"currencies":{"gold":2},"reason":"Replay-safe award"}`
	roomTestRequest(t, ctx, host, "POST", grant, buyer.AccessToken, award, 403, nil, grantKey)
	for range 2 {
		roomTestRequest(t, ctx, host, "POST", grant, operator.AccessToken, award, 200, nil, grantKey)
	}
	roomTestRequest(t, ctx, host, "GET", buyerPath+"/inventory", buyer.AccessToken, "", 200, &bag)
	if bag.Currencies[GoldCurrency] != 17 {
		t.Fatalf("operator grant applied more than once: %+v", bag)
	}
	accountDeletion := deletion.New(db, fixture.passwords, deletion.Effects{Purge: func(ctx context.Context, tx *sql.Tx, account string) error {
		return retireTestCharacters(ctx, tx, account, func(ctx context.Context, tx *sql.Tx, ids []string) error {
			if err := retireTestAssets(ctx, tx, ids); err != nil {
				return err
			}
			return trades.RetireCharactersTx(ctx, tx, ids)
		})
	}})
	retireTestAccount(t, ctx, fixture, accountDeletion, seller.ID)
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM trade_offers WHERE id = $1", offer.ID).Scan(&count); err != nil || count != 0 {
		t.Fatalf("departed account's trade persisted: %d, %v", count, err)
	}
	roomTestRequest(t, ctx, host, "GET", buyerPath+"/inventory", buyer.AccessToken, "", 200, &bag)
	if bag.Currencies[GoldCurrency] != 17 || len(bag.Items) != 1 {
		t.Fatalf("cleanup changed the other participant's inventory: %+v", bag)
	}
}
