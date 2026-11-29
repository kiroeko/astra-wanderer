package backend

import (
	"crypto/rand"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"

	economyapp "github.com/kiroeko/astra-wanderer/server/platform/application/economy"
	"github.com/kiroeko/astra-wanderer/server/platform/application/trading"
	economyhttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/economy"
	tradinghttp "github.com/kiroeko/astra-wanderer/server/platform/httpapi/trading"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresStandaloneInventoryAndTrading(t *testing.T) {
	fixture := testPostgresStore(t)
	ctx, db := t.Context(), fixture.DB()
	seller, sellerCharacter := roomTestPlayer(t, ctx, fixture)
	buyer, buyerCharacter := roomTestPlayer(t, ctx, fixture)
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
	players, _ := standalonePolicies(t, db, mux)
	if err := economyhttp.RegisterInventory(players, queries.Inventory); err != nil {
		t.Fatal(err)
	}
	if err := tradinghttp.RegisterPlayer(players, market); err != nil {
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
}
