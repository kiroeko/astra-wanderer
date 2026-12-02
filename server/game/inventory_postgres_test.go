package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity/characters"
)

func TestPostgresSharedBackpackAndMail(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	_, visitor, _ := progressionFixture(t, store)
	ctx := t.Context()
	alt, err := store.CreateCharacter(ctx, owner.AccountID, "Backpack teammate", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	suffix := strings.ToLower(rand.Text()[:8])
	ore, food, cone, task, keepsake := "ore-"+suffix, "food-"+suffix, "cone-"+suffix, "task-"+suffix, "keepsake-"+suffix
	rules := assets.InventoryRules{Limits: map[assets.Category]int{assets.Material: 1, assets.Important: 1, assets.LightCone: 2}, Items: map[string]assets.ItemDefinition{
		food: {Category: assets.Food}, cone: {Category: assets.LightCone}, task: {Category: assets.Important}, keepsake: {Category: assets.Important, Protected: true},
	}}
	start, err := (PlayerStart{}).WithInventory(&rules, DefaultGrowthRules())
	if err != nil {
		t.Fatal(err)
	}
	if err := start.PrepareInventory(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := postgres.InTx(cleanup, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, assets.PurgeCharactersTx(cleanup, tx, []string{owner.ID, alt.ID, visitor.ID})
		}); err != nil {
			t.Error(err)
		}
		// The test-owned rows have been removed, so their authored definitions can be removed too.
		defaults, err := (PlayerStart{}).WithInventory(nil, DefaultGrowthRules())
		if err != nil {
			t.Error(err)
			return
		}
		if err := defaults.PrepareInventory(cleanup, store.DB()); err != nil {
			t.Error(err)
		}
	})

	issue := func(profile characters.Profile, key string, reward assets.RewardBundle) assets.Delivery {
		t.Helper()
		result, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
			writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, profile.AccountID, profile.ID)
			if err != nil {
				return assets.Delivery{}, err
			}
			return writer.Deliver(ctx, assets.GoldCurrency, "inventory-test", key, reward)
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	issue(owner, "seed", assets.RewardBundle{Items: []assets.ItemStack{{Key: ore, Quantity: 998}, {Key: task, Quantity: 1}},
		Currencies: assets.WalletBalances{"gold": math.MaxUint64 - 2}})
	reward := assets.RewardBundle{Items: []assets.ItemStack{{Key: ore, Quantity: 3}, {Key: food, Quantity: 1000}, {Key: cone, Quantity: 3},
		{Key: keepsake, Quantity: 2}, {Key: "second-material-" + suffix, Quantity: 1}}, Currencies: assets.WalletBalances{"gold": 5}}
	result := issue(alt.Profile, "mixed", reward)
	if result.MailID == 0 || result.Currencies["gold"] != 2 || len(result.Items) != 3 || len(result.Mailed) != 6 ||
		result.Items[0].Quantity != 1 || result.Items[1].Quantity != 999 || result.Items[2].Quantity != 2 {
		t.Fatalf("wrong capacity split: %+v", result)
	}
	if again := issue(owner, "mixed", reward); !reflect.DeepEqual(again, result) {
		t.Fatalf("character change altered delivery replay: %+v", again)
	}
	if duplicate := issue(owner, "unique-again", assets.RewardBundle{Items: []assets.ItemStack{{Key: keepsake, Quantity: 1}}}); duplicate.MailID != 0 || len(duplicate.Items) != 0 {
		t.Fatalf("duplicate unique mail: %+v", duplicate)
	}
	for _, line := range result.Mailed {
		if (line.ExpiresAt == nil) != (line.Category == assets.Important || line.Category == assets.Currency) {
			t.Fatalf("wrong attachment lifetime: %+v", line)
		}
	}
	assertBag := func(account string) assets.Backpack {
		t.Helper()
		result, err := s.readBackpack(ctx, account)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	bag := assertBag(owner.AccountID)
	if bag.Currencies["gold"] != math.MaxUint64 || len(bag.Equipment) != 2 || bag.Equipment[0].ID == bag.Equipment[1].ID ||
		bag.Categories[assets.LightCone] != (assets.CategoryUse{Used: 2, Limit: 2}) || bag.Categories[assets.Material].Used != 1 {
		t.Fatalf("wrong shared inventory: %+v", bag)
	}
	if secondary, err := store.Inventory(ctx, owner.AccountID, alt.ID); err != nil || secondary.Currencies["gold"] != math.MaxUint64 || len(secondary.Items) != 3 {
		t.Fatalf("alternate character read did not use the shared backpack: %+v, %v", secondary, err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	s.RegisterRoutes(api)
	access := fixtureGameSession(t, store, owner.AccountID).AccessToken
	other := fixtureGameSession(t, store, visitor.AccountID).AccessToken
	const inventory = "/v1/player-save/inventory"
	mail := fmt.Sprintf("/v1/player-save/mail/%d", result.MailID)
	request := func(method, path, token, key, body string, status int) []byte {
		t.Helper()
		req := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		api.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, out.Code, status, out.Body)
		}
		return out.Body.Bytes()
	}
	if raw := request(http.MethodGet, inventory, access, "", "", 200); !strings.Contains(string(raw), `"gold":"18446744073709551615"`) {
		t.Fatalf("wallet lost exact digits over HTTP: %s", raw)
	}
	request(http.MethodPost, mail+"/claim", other, "foreign", "", 404)
	request(http.MethodDelete, mail, access, "", "", 409)
	request(http.MethodPost, mail+"/claim", access, "no-space", "", 409)
	discard := fmt.Sprintf(`{"item":%q,"quantity":1}`, ore)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", discard, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", discard, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", fmt.Sprintf(`{"equipment":%q}`, bag.Equipment[0].ID), 409)
	destroyGear := fmt.Sprintf(`{"equipment":%q}`, bag.Equipment[0].ID)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", destroyGear, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", destroyGear, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", discard, 409)
	repo, _ := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if spent, err := repo.Spend(ctx, alt.ID, "fixture", "unlock-slot", assets.WalletAmounts{"gold": 1}, assets.ItemStack{Key: task, Quantity: 1}); err != nil || !spent {
		t.Fatalf("could not use task item and currency: %t %v", spent, err)
	}
	first := request(http.MethodPost, mail+"/claim", access, "claim-part", "", 200)
	if again := request(http.MethodPost, mail+"/claim", access, "claim-part", "", 200); !slices.Equal(first, again) {
		t.Fatalf("claim retry changed the subset: %s / %s", first, again)
	}
	var claimed assets.MailClaim
	if err := json.Unmarshal(first, &claimed); err != nil || claimed.Currencies["gold"] != 1 || len(claimed.Items) != 3 || len(claimed.Remaining) != 4 {
		t.Fatalf("partial claim mismatch: %s (%v)", first, err)
	}
	request(http.MethodPost, inventory+"/destroy", access, "protected", fmt.Sprintf(`{"item":%q,"quantity":1}`, keepsake), 403)
	request(http.MethodDelete, mail, access, "", "", 409)
	archive, err := assets.ExportBackpack(ctx, store.DB(), owner.ID)
	if err != nil || !archive.Valid() {
		t.Fatalf("could not export shared backpack: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		writer, err := lockPlayerBackpack(ctx, tx, visitor.AccountID)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.RestoreBackpack(ctx, archive)
	}); err != nil {
		t.Fatal(err)
	}
	imported := assertBag(visitor.AccountID)
	if imported.Currencies["gold"] != math.MaxUint64 || !reflect.DeepEqual(imported.Equipment, assertBag(owner.AccountID).Equipment) {
		t.Fatalf("archive lost exact balance or equipment: %+v", imported)
	}
	if messages, err := assets.ReadMail(ctx, store.DB(), visitor.ID, 0); err != nil || len(messages) != 1 ||
		messages[0].ID == result.MailID || !reflect.DeepEqual(messages[0].Attachments, claimed.Remaining) {
		t.Fatalf("archive lost remaining attachments: %+v (%v)", messages, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE asset_mail_lines SET expires_at=statement_timestamp()-interval '1 second'
		WHERE mail_id=$1 AND expires_at IS NOT NULL`, result.MailID); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneInventoryMail(ctx); err != nil {
		t.Fatal(err)
	}
	request(http.MethodDelete, mail, access, "", "", 409)
	if spent, err := repo.Spend(ctx, owner.ID, "fixture", "wallet-space", assets.WalletAmounts{"gold": 2}, assets.ItemStack{}); err != nil || !spent {
		t.Fatalf("could not free remaining wallet amount: %t %v", spent, err)
	}
	request(http.MethodPost, mail+"/claim", access, "claim-rest", "", 200)
	request(http.MethodDelete, mail, access, "", "", 204)
	request(http.MethodPost, mail+"/claim", access, "claim-rest", "", 200)
	if final := assertBag(owner.AccountID); final.Currencies["gold"] != math.MaxUint64 || final.Categories[assets.Important].Used != 1 {
		t.Fatalf("incorrect final bag: %+v", final)
	}
	operator := rand.Text()
	grant := func(input assets.Grant) (assets.GrantReceipt, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.GrantReceipt, error) {
			writer, err := lockPlayerBackpack(ctx, tx, owner.AccountID)
			if err != nil {
				return assets.GrantReceipt{}, err
			}
			receipt, _, err := writer.PostGrant(ctx, assets.GoldCurrency, operator, "compensation", input)
			return receipt, err
		})
	}
	input := assets.Grant{Currencies: assets.WalletAmounts{"compensation": 5}, Reason: "Compensation fixture", ByMail: true}
	firstGrant, err := grant(input)
	secondGrant, again := grant(input)
	if err != nil || again != nil || firstGrant.Delivery == nil || firstGrant.Delivery.MailID == 0 || !reflect.DeepEqual(firstGrant, secondGrant) ||
		assertBag(owner.AccountID).Currencies["compensation"] != 0 {
		t.Fatalf("mailed compensation entered the bag or changed on retry: %+v %+v (%v %v)", firstGrant, secondGrant, err, again)
	}
	input.ByMail = false
	if _, err := grant(input); err != assets.ErrReceiptConflict {
		t.Fatalf("grant retry changed its delivery method: %v", err)
	}
}
