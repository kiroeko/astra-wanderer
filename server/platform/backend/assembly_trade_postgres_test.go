package backend

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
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
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/credentials"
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
	assetRepo, err := assets.NewRepository(db, GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("asset_commands", func(t *testing.T) {
		ctx := t.Context()
		owner, character := roomTestPlayer(t, ctx, fixture)
		receipt := rand.Text()
		item := assets.ItemStack{Key: "token", Quantity: 2}
		results := make(chan error, 2)
		for range 2 {
			go func() {
				results <- assetRepo.CreditReward(ctx, character.ID, "fixture", receipt, goldWalletDelta(4), item)
			}()
		}
		for range 2 {
			if err := <-results; err != nil {
				t.Error(err)
			}
		}
		if t.Failed() {
			return
		}
		if err := assetRepo.CreditReward(ctx, character.ID, "fixture", receipt, goldWalletDelta(5), item); !errors.Is(err, assets.ErrReceiptConflict) {
			t.Fatalf("reward key accepted different content: %v", err)
		}
		checkout := rand.Text()
		cost := assets.ItemStack{Key: item.Key, Quantity: 1}
		if spent, err := assetRepo.Spend(ctx, character.ID, "fixture", checkout, goldWalletDelta(5), cost); spent || err != nil {
			t.Fatalf("insufficient bundle was spent: %v (%v)", spent, err)
		}
		for range 2 {
			if spent, err := assetRepo.Spend(ctx, character.ID, "fixture", checkout, goldWalletDelta(3), cost); !spent || err != nil {
				t.Fatalf("spend or exact retry failed: %v (%v)", spent, err)
			}
		}
		if _, err := assetRepo.Spend(ctx, character.ID, "fixture", checkout, nil, cost); !errors.Is(err, assets.ErrReceiptConflict) {
			t.Fatalf("spend key accepted different content: %v", err)
		}
		held, err := queries.Inventory(ctx, owner.ID, character.ID)
		if err != nil || held.Currencies[GoldCurrency] != 1 || len(held.Items) != 1 || held.Items[0] != cost {
			t.Fatalf("unexpected inventory after retries: %+v (%v)", held, err)
		}
		ledger, err := economyapp.ReadLedger(ctx, db, character.ID, 0)
		if err != nil || len(ledger) != 2 {
			t.Fatalf("expected one reward and one spend in the ledger: %v (%v)", ledger, err)
		}
	})
	if err := assetRepo.CreditReward(ctx, sellerCharacter.ID, "fixture", rand.Text(), nil, assets.ItemStack{Key: "medal", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	if err := assetRepo.CreditReward(ctx, buyerCharacter.ID, "fixture", rand.Text(), assets.WalletAmounts{GoldCurrency: 20}, assets.ItemStack{}); err != nil {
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
			if err := assets.PurgeCharactersTx(ctx, tx, ids); err != nil {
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

	t.Run("retiring_account_blocks_exchange", func(t *testing.T) {
		ctx := t.Context()
		seller, listed := roomTestPlayer(t, ctx, fixture)
		buyer, buyerCharacter := roomTestPlayer(t, ctx, fixture)
		item := assets.ItemStack{Key: "retirement-medal", Quantity: 1}
		for _, character := range []string{listed.ID, buyerCharacter.ID} {
			if err := assetRepo.CreditReward(ctx, character, "fixture", rand.Text(), goldWalletDelta(10), item); err != nil {
				t.Fatal(err)
			}
		}
		asOwner := func(owner, character string) error {
			_, err := InTx(ctx, fixture, func(tx *sql.Tx) (assets.Writer, error) {
				return assets.LockOwnedActiveCharacterTx(ctx, tx, owner, character)
			})
			return err
		}
		if err := asOwner(buyer.ID, listed.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("wrong owner received a character asset writer: %v", err)
		}
		offer, err := market.OfferTrade(ctx, seller.ID, listed.ID, buyerCharacter.ID, rand.Text(), item, 5)
		if err != nil {
			t.Fatal(err)
		}
		_, receipt := credentials.NewToken()
		// Leave the account in the deletion queue so its offer and assets still exist.
		if _, err := InTx(ctx, fixture, func(tx *sql.Tx) (deletion.Status, error) {
			if err := identity.LockAccountForUpdate(ctx, tx, seller.ID); err != nil {
				return deletion.Status{}, err
			}
			return accountDeletion.EnqueueTx(ctx, tx, seller.ID, receipt)
		}); err != nil {
			t.Fatal(err)
		}
		if err := asOwner(seller.ID, listed.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("retiring owner received a character asset writer: %v", err)
		}
		roomTestRequest(t, ctx, host, "POST", "/v1/trades/"+offer.ID+"/accept", buyer.AccessToken, "", http.StatusNotFound, nil)
		if _, err := market.OfferTrade(ctx, buyer.ID, buyerCharacter.ID, listed.ID, rand.Text(), item, 5); !errors.Is(err, ErrNotFound) {
			t.Fatalf("new offer to a retiring participant: %v", err)
		}
		var status string
		var ledgerEntries int
		if err := db.QueryRowContext(ctx, `SELECT status, (SELECT count(*) FROM asset_ledger
			WHERE source='trade' AND receipt_id=$1) FROM trade_offers WHERE id=$1`, offer.ID).
			Scan(&status, &ledgerEntries); err != nil || status != "open" || ledgerEntries != 0 {
			t.Fatalf("rejected exchange changed offer or ledger: %s, %d (%v)", status, ledgerEntries, err)
		}
		inventory, err := queries.Inventory(ctx, buyer.ID, buyerCharacter.ID)
		if err != nil || inventory.Currencies[GoldCurrency] != 10 || len(inventory.Items) != 1 || inventory.Items[0] != item {
			t.Fatalf("rejected exchange changed buyer balance or inventory: %+v (%v)", inventory, err)
		}
	})
}
