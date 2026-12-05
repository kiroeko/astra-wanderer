package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/backpack"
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
	ore, filler, a, b, food := "ore-"+suffix, "filler-"+suffix, "a-"+suffix, "b-"+suffix, "food-"+suffix
	cone4, cone5, relic4, relic5 := "cone4-"+suffix, "cone5-"+suffix, "relic4-"+suffix, "relic5-"+suffix
	task, keepsake := "task-"+suffix, "keepsake-"+suffix
	template := assets.MailText{Title: "Exploration rewards", Body: "The whole reward is ready in the attachments."}
	rules := assets.InventoryRules{Limits: map[assets.Category]int{assets.Material: 3, assets.Important: 1, assets.LightCone: 2}, Items: map[string]assets.ItemDefinition{
		food: {Category: assets.Food}, cone4: {Category: assets.LightCone, Rarity: 4}, cone5: {Category: assets.LightCone, Rarity: 5},
		relic4: {Category: assets.Relic, Rarity: 4}, relic5: {Category: assets.Relic, Rarity: 5},
		task: {Category: assets.Important}, keepsake: {Category: assets.Important, Protected: true},
	}, MailTemplates: map[string]assets.MailText{"inventory-test": template}}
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

	deliver := func(profile characters.Profile, key string, reward assets.RewardBundle) (assets.Delivery, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.Delivery, error) {
			writer, err := assets.LockOwnedActiveCharacterTx(ctx, tx, profile.AccountID, profile.ID)
			if err != nil {
				return assets.Delivery{}, err
			}
			return writer.Deliver(ctx, assets.GoldCurrency, "inventory-test", key, reward)
		})
	}
	issue := func(profile characters.Profile, key string, reward assets.RewardBundle) assets.Delivery {
		t.Helper()
		result, err := deliver(profile, key, reward)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	seed := issue(owner, "seed", assets.RewardBundle{Items: []assets.ItemStack{
		{Key: ore, Quantity: 998}, {Key: filler, Quantity: 1}, {Key: task, Quantity: 1}, {Key: "trail-emblem", Quantity: 1},
	}, Currencies: assets.WalletBalances{"gold": math.MaxUint64 - 2}})
	if len(seed.Mail) != 0 || len(seed.Items) != 4 || seed.Currencies["gold"] != math.MaxUint64-2 {
		t.Fatalf("a grant with enough space did not land together: %+v", seed)
	}
	reward := assets.RewardBundle{Items: []assets.ItemStack{{Key: ore, Quantity: 3}, {Key: a, Quantity: 1}, {Key: b, Quantity: 1},
		{Key: food, Quantity: 2}, {Key: cone4, Quantity: 1}, {Key: cone5, Quantity: 1}, {Key: relic4, Quantity: 1},
		{Key: relic5, Quantity: 1}, {Key: keepsake, Quantity: 2}}, Currencies: assets.WalletBalances{"gold": 5}}
	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE asset_mail ADD CONSTRAINT reject_long_term_fixture
		CHECK (source <> 'inventory-test' OR expires_at IS NOT NULL) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	_, rejected := deliver(alt.Profile, "mixed", reward)
	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE asset_mail DROP CONSTRAINT reject_long_term_fixture`); err != nil {
		t.Fatal(err)
	}
	if messages, err := assets.ReadMail(ctx, store.DB(), owner.ID, 0); rejected == nil || err != nil || len(messages) != 0 {
		t.Fatalf("failure to write the second envelope left a partial reward: %+v (%v / %v)", messages, rejected, err)
	}
	result := issue(alt.Profile, "mixed", reward)
	if !result.Valid() || len(result.Items)+len(result.Currencies) != 0 || len(result.Mail) != 2 {
		t.Fatalf("whole reward did not move to mail: %+v", result)
	}
	expiring, durable := result.Mail[0], result.Mail[1]
	if expiring.MailText != template || durable.MailText != template {
		t.Fatalf("split mail did not use the configured text: %+v", result.Mail)
	}
	assertAttachments := func(mail assets.Mail, expected map[string]uint64) {
		t.Helper()
		actual := make(map[string]uint64)
		for _, line := range mail.Attachments {
			actual[line.Key] = line.Quantity
		}
		if !reflect.DeepEqual(actual, expected) {
			t.Fatalf("mail %d has attachments %v, want %v", mail.ID, actual, expected)
		}
	}
	assertAttachments(expiring, map[string]uint64{ore: 3, a: 1, b: 1, food: 2, cone4: 1, relic4: 1})
	assertAttachments(durable, map[string]uint64{cone5: 1, relic5: 1, keepsake: 1, "gold": 5})
	if expiring.ExpiresAt == nil || !expiring.ExpiresAt.Equal(expiring.SentAt.Add(30*24*time.Hour)) || durable.ExpiresAt != nil {
		t.Fatalf("inconsistent expiry groups: %+v / %+v", expiring, durable)
	}
	if again := issue(owner, "mixed", reward); !reflect.DeepEqual(again, result) {
		t.Fatalf("character change altered delivery replay: %+v", again)
	}
	if duplicate := issue(owner, "unique-again", assets.RewardBundle{Items: []assets.ItemStack{{Key: keepsake, Quantity: 1}}}); len(duplicate.Mail)+len(duplicate.Items) != 0 {
		t.Fatalf("duplicate unique mail: %+v", duplicate)
	}
	assertBag := func(account string) assets.Backpack {
		t.Helper()
		result, err := backpack.Read(ctx, store.DB(), account)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	bag := assertBag(owner.AccountID)
	if bag.Currencies["gold"] != math.MaxUint64-2 || len(bag.Equipment) != 1 ||
		bag.Categories[assets.LightCone] != (assets.CategoryUse{Used: 1, Limit: 2}) || bag.Categories[assets.Material].Used != 2 {
		t.Fatalf("wrong shared inventory: %+v", bag)
	}
	if secondary, err := store.Inventory(ctx, owner.AccountID, alt.ID); err != nil || secondary.Currencies["gold"] != math.MaxUint64-2 || len(secondary.Items) != 3 {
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
	mailPath := func(id int64) string { return fmt.Sprintf("/v1/player-save/mail/%d", id) }
	temporaryMail, durableMail := mailPath(expiring.ID), mailPath(durable.ID)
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
	request(http.MethodPost, temporaryMail+"/claim", other, "foreign", "", 404)
	var mailbox []assets.Mail
	if err := json.Unmarshal(request(http.MethodGet, "/v1/player-save/mail", access, "", "", 200), &mailbox); err != nil ||
		len(mailbox) != 2 || mailbox[0].MailText != template || mailbox[1].MailText != template {
		t.Fatalf("mail text did not reach the player's inbox: %+v (%v)", mailbox, err)
	}
	request(http.MethodDelete, temporaryMail, access, "", "", 409)
	request(http.MethodPost, temporaryMail+"/claim", access, "claim-temporary", "", 409)
	request(http.MethodPost, durableMail+"/claim", access, "claim-durable", "", 409)
	discard := fmt.Sprintf(`{"item":%q,"quantity":2}`, ore)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", discard, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", discard, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-ore", fmt.Sprintf(`{"equipment":%q}`, bag.Equipment[0].ID), 409)
	destroyGear := fmt.Sprintf(`{"equipment":%q}`, bag.Equipment[0].ID)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", destroyGear, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", destroyGear, 200)
	request(http.MethodPost, inventory+"/destroy", access, "free-gear", discard, 409)
	request(http.MethodPost, temporaryMail+"/claim", access, "claim-temporary", "", 409)
	if kept := assertBag(owner.AccountID); kept.Categories[assets.Material].Used != 2 || len(kept.Equipment) != 0 {
		t.Fatalf("claim with one free slot partially applied multiple attachments: %+v", kept)
	}
	repo, _ := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if spent, err := repo.Spend(ctx, alt.ID, "fixture", "unlock-slot", assets.WalletAmounts{"gold": 3}, assets.ItemStack{Key: task, Quantity: 1}); err != nil || !spent {
		t.Fatalf("could not use task item and currency: %t %v", spent, err)
	}
	archive, err := assets.ExportBackpack(ctx, store.DB(), owner.ID)
	if err != nil || !archive.Valid() {
		t.Fatalf("could not export shared backpack: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		writer, err := backpack.LockTx(ctx, tx, visitor.AccountID)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, writer.RestoreBackpack(ctx, archive)
	}); err != nil {
		t.Fatal(err)
	}
	imported := assertBag(visitor.AccountID)
	if imported.Currencies["gold"] != math.MaxUint64-5 || !reflect.DeepEqual(imported.Equipment, assertBag(owner.AccountID).Equipment) {
		t.Fatalf("archive lost exact balance or equipment: %+v", imported)
	}
	messages, err := assets.ReadMail(ctx, store.DB(), visitor.ID, 0)
	if err != nil || len(messages) != 2 || messages[0].ID == durable.ID || messages[0].ExpiresAt != nil ||
		messages[1].ID == expiring.ID || messages[1].ExpiresAt == nil || !messages[1].ExpiresAt.Equal(*expiring.ExpiresAt) ||
		messages[0].MailText != template || messages[1].MailText != template {
		t.Fatalf("archive lost envelope identity or expiry: %+v (%v)", messages, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE asset_mail SET created_at=statement_timestamp()-interval '721 hours',
		expires_at=statement_timestamp()-interval '1 hour' WHERE id=$1`, messages[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.PruneInventoryMail(ctx); err != nil {
		t.Fatal(err)
	}
	if messages, err := assets.ReadMail(ctx, store.DB(), visitor.ID, 0); err != nil || len(messages) != 2 ||
		len(messages[0].Attachments) != 4 || len(messages[1].Attachments) != 0 {
		t.Fatalf("expiry discarded the wrong envelope: %+v (%v)", messages, err)
	}
	request(http.MethodPost, inventory+"/destroy", access, "free-slot", fmt.Sprintf(`{"item":%q,"quantity":1}`, filler), 200)
	var claims [2][]byte
	var pending sync.WaitGroup
	for i := range claims {
		pending.Go(func() {
			claims[i] = request(http.MethodPost, temporaryMail+"/claim", access, "claim-temporary", "", 200)
		})
	}
	pending.Wait()
	var claimed assets.RewardBundle
	if !slices.Equal(claims[0], claims[1]) || json.Unmarshal(claims[0], &claimed) != nil || len(claimed.Items) != 6 {
		t.Fatalf("whole attachment claim was split or replay changed: %s / %s", claims[0], claims[1])
	}
	request(http.MethodPost, durableMail+"/claim", access, "claim-temporary", "", 409)
	request(http.MethodPost, durableMail+"/claim", access, "claim-durable", "", 200)
	request(http.MethodPost, inventory+"/destroy", access, "protected", fmt.Sprintf(`{"item":%q,"quantity":1}`, keepsake), 403)
	request(http.MethodDelete, temporaryMail, access, "", "", 204)
	request(http.MethodPost, temporaryMail+"/claim", access, "claim-temporary", "", 200)
	if raw := request(http.MethodGet, inventory, access, "", "", 200); !strings.Contains(string(raw), `"gold":"18446744073709551615"`) {
		t.Fatalf("wallet lost exact digits over HTTP: %s", raw)
	}
	if final := assertBag(owner.AccountID); final.Currencies["gold"] != math.MaxUint64 ||
		final.Categories[assets.Important].Used != 1 || len(final.Equipment) != 4 {
		t.Fatalf("incorrect final bag: %+v", final)
	}
	operator := rand.Text()
	grant := func(key string, input assets.Grant) (assets.GrantReceipt, error) {
		return postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (assets.GrantReceipt, error) {
			writer, err := backpack.LockTx(ctx, tx, owner.AccountID)
			if err != nil {
				return assets.GrantReceipt{}, err
			}
			receipt, _, err := writer.PostGrant(ctx, assets.GoldCurrency, operator, key, input)
			return receipt, err
		})
	}
	compensation := assets.MailText{Title: "Travel compensation", Body: "Your route was interrupted.\nPlease accept these tokens."}
	input := assets.Grant{Currencies: assets.WalletAmounts{"compensation": 5}, Reason: "Compensation fixture", ByMail: true, MailText: &compensation}
	firstGrant, err := grant("compensation", input)
	secondGrant, again := grant("compensation", input)
	if err != nil || again != nil || firstGrant.Delivery == nil || len(firstGrant.Delivery.Mail) != 1 || !reflect.DeepEqual(firstGrant, secondGrant) ||
		firstGrant.Delivery.Mail[0].MailText != compensation || assertBag(owner.AccountID).Currencies["compensation"] != 0 {
		t.Fatalf("mailed compensation entered the bag or changed on retry: %+v %+v (%v %v)", firstGrant, secondGrant, err, again)
	}
	changed := compensation
	changed.Body = "Different message"
	input.MailText = &changed
	if _, err := grant("compensation", input); err != assets.ErrReceiptConflict {
		t.Fatalf("grant retry changed only the mail text: %v", err)
	}
	input.MailText = nil
	input.ByMail = false
	if _, err := grant("compensation", input); err != assets.ErrReceiptConflict {
		t.Fatalf("grant retry changed its delivery method: %v", err)
	}
	input = assets.Grant{Item: assets.ItemStack{Key: "stack-limit-test", Quantity: assets.StackLimit + 1}, Reason: "Stack limit", ByMail: true}
	if _, err := grant("oversized", input); !errors.Is(err, assets.ErrInvalid) {
		t.Fatalf("the operator queued an attachment that could never be claimed: %v", err)
	}
	input.Item.Quantity = assets.StackLimit
	limit, err := grant("oversized", input)
	if err != nil || limit.Delivery == nil || len(limit.Delivery.Mail) != 1 || len(limit.Delivery.Mail[0].Attachments) != 1 ||
		limit.Delivery.Mail[0].Attachments[0].Quantity != assets.StackLimit {
		t.Fatalf("a valid boundary grant could not reuse the uncommitted request: %+v (%v)", limit, err)
	}
}
