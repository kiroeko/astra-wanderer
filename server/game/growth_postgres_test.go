package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/leveling"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresCharacterGrowthUsesConfirmedMaterialsAndChangesAdmission(t *testing.T) {
	store := testStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	template := func(key, name string, required bool) backend.CharacterTemplate {
		return backend.CharacterTemplate{Key: key, Name: name, Initial: []byte(`{"level":1,"attributes":{"max_health":200,"attack_damage":10},"title":"kept"}`),
			RequiresAcquisition: required}
	}
	starter, archer := template("vanguard", "Vanguard", false), template("farshot", "Farshot", true)
	templates, err := roles.NewTemplateCatalog([]roles.TemplateSpec{
		{Key: starter.Key, Name: starter.Name, Initial: starter.Initial},
		{Key: archer.Key, Name: archer.Name, Initial: archer.Initial,
			ProjectileActions: []uint32{exploration.ChargedArrowAction}, UnlockCost: &backend.ItemStack{Key: "forest-mark", Quantity: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := DefaultGrowthRules()
	rules.ExperienceMaterials = append(rules.ExperienceMaterials, leveling.Material{Key: "forest-mark", Track: leveling.CharacterTrack, Experience: 125})
	service := &Service{Store: store, growth: rules, templates: templates}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: templates.Public()})
	if err != nil {
		t.Fatal(err)
	}
	service.RegisterGrowthRoutes(api)
	host := httptest.NewServer(api)
	defer host.Close()
	login := func() (account, token string) {
		t.Helper()
		username, password := strings.ToLower(rand.Text()), rand.Text()
		created, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: username, DisplayName: "Growth fixture", Password: password}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		session, err := store.Login(ctx, username, password)
		if err != nil {
			t.Fatal(err)
		}
		return created.ID, session.AccessToken
	}
	account, token := login()
	_, stranger := login()
	request := func(method, path, bearer, key, body string, status int, target any) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, host.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+bearer)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		response, err := host.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		if response.StatusCode != status {
			message, _ := io.ReadAll(response.Body)
			t.Fatalf("%s returned %d, want %d: %s", path, response.StatusCode, status, message)
		}
		if target != nil {
			if err := json.NewDecoder(response.Body).Decode(target); err != nil {
				t.Fatal(err)
			}
		}
	}
	request("POST", "/v1/characters", token, "", `{"template":"farshot","name":"Free archer"}`, 403, nil)
	var character backend.Character
	request("POST", "/v1/characters", token, "", `{"template":"vanguard","name":"Vanguard"}`, 201, &character)
	path := "/v1/characters/" + character.ID + "/growth"
	const recipe = `{"item":"trail-emblem"}`
	request("GET", path, stranger, "", "", 404, nil)
	request("POST", path+"/equipment/craft", token, "before-drop", recipe, 409, nil)
	request("POST", path+"/acquire", token, "too-early", `{"template":"farshot"}`, 409, nil)
	const useMaterial = `{"materials":[{"key":"forest-mark","quantity":1}]}`
	request("POST", path+"/experience", token, "experience", useMaterial, 409, nil)
	world := rand.Text()
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO world_states (id,owner_id,mode_key,format_version,state_data,personal)
		VALUES ($1,$2,'expedition',1,'{}'::jsonb,true)`, world, account); err != nil {
		t.Fatal(err)
	}
	for _, node := range []exploration.CollectionNode{
		{Key: "supplies", Kind: "chest", Reward: exploration.Drop{Item: "forest-supply", Quantity: 1}},
		{Key: "marks", Kind: "chest", Reward: exploration.Drop{Item: "forest-mark", Quantity: 5}},
	} {
		if _, err := backend.InTx(ctx, store, func(tx *sql.Tx) (exploration.CollectionReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, account, character.ID)
			if err != nil {
				return exploration.CollectionReceipt{}, err
			}
			return service.claimCollectionTx(ctx, tx, lootLocation{worldID: world, mapKey: "expedition"}, profile.Profile, node, 1, true, nil)
		}); err != nil {
			t.Fatal(err)
		}
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, character.ID, "test", "training-gold", assets.WalletAmounts{assets.GoldCurrency: 100}, assets.ItemStack{}); err != nil {
		t.Fatal(err)
	}
	var grown, replayed growthView
	before, err := store.Character(ctx, account, character.ID)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		if _, err := store.DB().ExecContext(ctx, `ALTER TABLE character_growth_actions ADD CONSTRAINT reject_equipment_receipt
			CHECK (request_id <> 'equip') NOT VALID`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if _, err := store.DB().ExecContext(cleanup, `ALTER TABLE character_growth_actions DROP CONSTRAINT reject_equipment_receipt`); err != nil {
				t.Error(err)
			}
		}()
		request("POST", path+"/equipment/craft", token, "equip", recipe, 500, nil)
		current, err := store.Character(ctx, account, character.ID)
		if err != nil || current.Revision != before.Revision {
			t.Fatalf("failed growth receipt left a changed character: revision %d (%v)", current.Revision, err)
		}
		var materials, ledger, receipts int
		if err := store.DB().QueryRowContext(ctx, `SELECT
			(SELECT quantity FROM item_stacks WHERE character_id = $1 AND item_key = 'forest-supply'),
			(SELECT count(*) FROM asset_ledger WHERE character_id = $1 AND source = 'growth'),
			(SELECT count(*) FROM character_growth_actions WHERE account_id = $2 AND request_id = 'equip')`,
			character.ID, account).Scan(&materials, &ledger, &receipts); err != nil || materials != 1 || ledger != 0 || receipts != 0 {
			t.Fatalf("failed growth receipt leaked a spend: materials=%d ledger=%d receipts=%d (%v)", materials, ledger, receipts, err)
		}
	}()
	var crafted, craftRetry growthGear
	request("POST", path+"/equipment/craft", token, "equip", recipe, 200, &crafted)
	request("POST", path+"/equipment/craft", token, "equip", recipe, 200, &craftRetry)
	if crafted.InstanceID == "" || crafted.InstanceID != craftRetry.InstanceID {
		t.Fatalf("craft retry returned different items: %+v, %+v", crafted, craftRetry)
	}
	equipment := fmt.Sprintf(`{"slot":"light-cone","item":%q}`, crafted.InstanceID)
	request("POST", path+"/equipment", token, "wear", equipment, 200, &grown)
	request("POST", path+"/equipment", token, "wear", equipment, 200, &replayed)
	if grown.Level != 1 || grown.Experience != 0 {
		t.Fatalf("collecting items automatically applied character experience: %+v", grown)
	}
	var materialRetry growthView
	request("POST", path+"/experience", token, "experience", useMaterial, 200, &grown)
	request("POST", path+"/experience", token, "experience", useMaterial, 200, &materialRetry)
	request("POST", path+"/experience", token, "experience", `{"materials":[{"key":"forest-mark","quantity":2}]}`, 409, nil)
	if materialRetry.Experience != grown.Experience || materialRetry.Level != grown.Level {
		t.Fatalf("experience material replay changed the result: %+v", materialRetry)
	}
	if grown.Level != 2 || grown.Experience != 25 || grown.Stats.MaxHealth != 205 || grown.Stats.AttackDamage != 16 ||
		grown.Stats.RangedDamageBonus != 6 || len(grown.Equipment) != 1 || len(replayed.Equipment) != 1 ||
		grown.Equipment[0].InstanceID == "" || grown.Equipment[0].InstanceID != replayed.Equipment[0].InstanceID {
		t.Fatalf("incorrect growth or replay: %+v / %+v", grown, replayed)
	}
	if err := store.SaveCharacter(ctx, account, character.ID, character.Revision, character.Save.Data); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("stale checkpoint could overwrite growth: %v", err)
	}
	request("POST", path+"/equipment", token, "wear", `{"slot":"light-cone","item":""}`, 409, nil)
	assertProfile := func(id string, expectedDamage, expectedRanged int32, hasCharged bool) {
		t.Helper()
		current, err := store.Character(ctx, account, id)
		if err != nil {
			t.Fatal(err)
		}
		member, err := service.ownedFormationProfile(ctx, store.DB(), account, id)
		profile := member.Profile
		if err != nil || profile.Validate() != nil || profile.Attributes.Damage == nil ||
			*profile.Attributes.Damage != expectedDamage || profile.RangedDamageBonus != expectedRanged ||
			slices.Contains(profile.ProjectileActions, exploration.ChargedArrowAction) != hasCharged ||
			!strings.Contains(string(current.Save.Data), `"kept"`) {
			t.Fatalf("wrong effective combat admission: %+v, %v", profile, err)
		}
	}
	assertProfile(character.ID, 16, 6, false)
	request("POST", path+"/equipment", token, "unequip", `{"slot":"light-cone","item":""}`, 200, &grown)
	if grown.Stats.AttackDamage != 11 || len(grown.Equipment) != 0 {
		t.Fatalf("unequip changed earned level or left attack bonus: %+v", grown)
	}
	request("POST", path+"/equipment", token, "reequip", equipment, 200, &grown)
	if len(grown.Equipment) != 1 || grown.Equipment[0].InstanceID != replayed.Equipment[0].InstanceID {
		t.Fatalf("equipping the owned item did not preserve its instance: %+v", grown)
	}
	var first, retry, duplicate roles.AcquisitionReceipt
	request("POST", path+"/acquire", token, "acquire", `{"template":"farshot"}`, 200, &first)
	request("POST", path+"/acquire", token, "acquire", `{"template":"farshot"}`, 200, &retry)
	request("POST", path+"/acquire", token, "duplicate", `{"template":"farshot"}`, 200, &duplicate)
	if !first.Created || first.CopiesReceived != 1 || first.Item != nil || first != retry || duplicate.Created ||
		duplicate.CharacterID != first.CharacterID || duplicate.CopiesReceived != 2 || duplicate.Item == nil ||
		*duplicate.Item != (assets.ItemStack{Key: "constellation.farshot", Quantity: 1}) {
		t.Fatalf("role acquisition did not create one instance and grant its material: %+v, %+v, %+v", first, retry, duplicate)
	}
	assertProfile(first.CharacterID, 10, 0, true)
	request("POST", path+"/acquire", token, "no-material", `{"template":"farshot"}`, 409, nil)
	var inventory, spendCount, spent int
	if err := store.DB().QueryRowContext(ctx, `SELECT (SELECT sum(quantity) FROM item_stacks WHERE character_id=$1), count(*), -sum(item_delta)
		FROM asset_ledger WHERE character_id=$1 AND source='growth'`, character.ID).Scan(&inventory, &spendCount, &spent); err != nil || inventory != 1 || spendCount != 4 || spent != 6 {
		t.Fatalf("materials were not consumed exactly once: inventory=%d, writes=%d, total=%d, %v", inventory, spendCount, spent, err)
	}
}

func TestPostgresCharacterCopiesGrantMaterialsThenOverflow(t *testing.T) {
	store := testStore(t)
	s, protagonist, _ := progressionFixture(t, store)
	ctx := t.Context()
	const catalyst, cost, draw, currency = "sky-echo", "role-invitation", "role-draw", "wish-points"
	specs := append(s.templates.Definitions(), roles.TemplateSpec{Key: "scout", Name: "Scout", Initial: json.RawMessage(`{"level":1}`),
		UnlockCost: &assets.ItemStack{Key: cost, Quantity: 1}, ConstellationMaterial: catalyst})
	templates, err := roles.NewTemplateCatalog(specs)
	if err != nil {
		t.Fatal(err)
	}
	s.templates = templates
	s.growth.DuplicateOverflow = roles.DuplicateOverflowSpec{DrawItem: draw, Currency: currency, Points: 3}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, protagonist.ID, "test", "invitations", nil, assets.ItemStack{Key: cost, Quantity: 9}); err != nil {
		t.Fatal(err)
	}
	account := protagonist.AccountID
	acquire := growthRequest{Character: protagonist.ID, Template: "scout", Operation: "acquire"}
	mutate := func(key string, request growthRequest, target any) {
		t.Helper()
		result, err := s.mutateGrowth(ctx, account, key, request)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if err := json.Unmarshal(result, target); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
	}
	var first roles.AcquisitionReceipt
	mutate("copy-1", acquire, &first)
	if !first.Created || first.CopiesReceived != 1 || first.Item != nil {
		t.Fatalf("first copy did not create exactly one character: %+v", first)
	}
	refine := growthRequest{Character: first.CharacterID, Operation: "constellation"}
	if _, err := s.mutateGrowth(ctx, account, "refine-early", refine); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("constellation increased without entitlement: %v", err)
	}
	for copy := int64(2); copy <= 7; copy++ {
		var receipt roles.AcquisitionReceipt
		mutate(fmt.Sprintf("copy-%d", copy), acquire, &receipt)
		if receipt.Created || receipt.CharacterID != first.CharacterID || receipt.CopiesReceived != copy || receipt.Points != 0 ||
			receipt.Item == nil || *receipt.Item != (assets.ItemStack{Key: catalyst, Quantity: 1}) {
			t.Fatalf("incorrect reward on copy %d: %+v", copy, receipt)
		}
	}
	assertInventory := func(want map[string]int64, points uint64) {
		t.Helper()
		stacks, err := assets.ReadItems(ctx, store.DB(), protagonist.ID)
		if err != nil || len(stacks) != len(want) {
			t.Fatalf("stacks = %+v, want %v (%v)", stacks, want, err)
		}
		for _, stack := range stacks {
			if stack.Quantity != want[stack.Key] {
				t.Fatalf("unexpected item stack %+v, want %v", stack, want)
			}
		}
		wallet, err := assets.ReadWallet(ctx, store.DB(), protagonist.ID)
		if err != nil || wallet[currency] != points {
			t.Fatalf("wallet = %+v, want %d points (%v)", wallet, points, err)
		}
	}
	assertGrowth := func(copies int64, rank int, materials int64) {
		t.Helper()
		view, err := s.characterGrowth(ctx, account, first.CharacterID)
		if err != nil || view.Level != 1 || view.CopiesReceived != copies || view.Refinement != rank ||
			view.Stats.AttackDamage != 10 || len(view.Skills) != 3 || view.Skills[0].EffectiveLevel != 1+(rank/2)*2 ||
			view.Constellation == nil || view.Constellation.Quantity != materials ||
			view.Constellation.Available != (materials > 0 && rank < roles.MaxConstellations) {
			t.Fatalf("growth view = %+v, constellation = %+v (%v)", view, view.Constellation, err)
		}
	}
	func() {
		if _, err := store.DB().ExecContext(ctx, `ALTER TABLE character_growth_actions ADD CONSTRAINT reject_copy_eight
			CHECK (request_id <> 'copy-8') NOT VALID`); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := store.DB().ExecContext(ctx, `ALTER TABLE character_growth_actions DROP CONSTRAINT reject_copy_eight`); err != nil {
				t.Error(err)
			}
		}()
		if _, err := s.mutateGrowth(ctx, account, "copy-8", acquire); err == nil {
			t.Fatal("an acquisition succeeded without an operation receipt")
		}
		assertGrowth(7, 0, 6)
		assertInventory(map[string]int64{cost: 2, catalyst: 6}, 0)
	}()
	type response struct {
		data json.RawMessage
		err  error
	}
	replies := make(chan response, 2)
	for range 2 {
		go func() {
			data, err := s.mutateGrowth(ctx, account, "copy-8", acquire)
			replies <- response{data, err}
		}()
	}
	a, b := <-replies, <-replies
	var overflow, replay roles.AcquisitionReceipt
	if a.err != nil || b.err != nil || json.Unmarshal(a.data, &overflow) != nil || json.Unmarshal(b.data, &replay) != nil ||
		!reflect.DeepEqual(overflow, replay) ||
		overflow.CopiesReceived != 8 || overflow.Currency != currency || overflow.Points != 3 || overflow.Item == nil ||
		*overflow.Item != (assets.ItemStack{Key: draw, Quantity: 1}) {
		t.Fatalf("eighth copy did not issue one replayable overflow reward: %s (%v), %s (%v)", a.data, a.err, b.data, b.err)
	}
	if _, err := s.mutateGrowth(ctx, account, "copy-8", refine); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("an unrelated operation reused an acquisition receipt: %v", err)
	}
	assertGrowth(8, 0, 6)
	assertInventory(map[string]int64{cost: 1, catalyst: 6, draw: 1}, 3)
	for rank := 1; rank <= roles.MaxConstellations; rank++ {
		key := fmt.Sprintf("rank-%d", rank)
		for range 2 {
			var grown growthView
			mutate(key, refine, &grown)
			if grown.Refinement != rank {
				t.Fatalf("constellation receipt = %d, want %d", grown.Refinement, rank)
			}
		}
	}
	if _, err := s.mutateGrowth(ctx, account, "too-high", refine); !errors.Is(err, errMaxRefinement) {
		t.Fatalf("a seventh constellation was permitted: %v", err)
	}
	var ninth roles.AcquisitionReceipt
	mutate("copy-9", acquire, &ninth)
	assertGrowth(9, 6, 0)
	assertInventory(map[string]int64{draw: 2}, 6)
	roster, err := store.Characters(ctx, account)
	if err != nil || len(roster) != 2 {
		t.Fatalf("duplicates inflated the roster: %+v (%v)", roster, err)
	}
}

func TestPostgresExperienceMaterialUsesCampaignBackpack(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	learner, err := store.CreateCharacter(ctx, owner.AccountID, "Learner", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	request := growthRequest{Character: learner.ID, Operation: "experience", Materials: []assets.ItemStack{
		{Key: "character-exp-large", Quantity: 1}, {Key: "character-exp-small", Quantity: 1},
	}}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "training", request); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("experience was granted without a confirmed material: %v", err)
	}
	node, found := s.layouts[save.WorldMode].CollectionNode("camp-supply")
	if !found {
		t.Fatal("missing forest supplies")
	}
	node.Reward = exploration.Drop{Item: "character-exp-large", Quantity: 1}
	_, err = backend.InTx(ctx, store, func(tx *sql.Tx) (exploration.CollectionReceipt, error) {
		return s.claimCollectionTx(ctx, tx, lootLocation{worldID: save.WorldID, mapKey: save.WorldMode}, owner, node, 1, true, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "test", "training-bundle", assets.WalletAmounts{assets.GoldCurrency: 100},
		assets.ItemStack{Key: "character-exp-small", Quantity: 1}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := s.mutateGrowth(ctx, owner.AccountID, "training", request)
		var learned growthView
		if err != nil || json.Unmarshal(result, &learned) != nil || learned.CharacterID != learner.ID || learned.Level != 2 || learned.Experience != 25 {
			t.Fatalf("training did not apply the confirmed material to the selected character: %+v, %v", learned, err)
		}
	}
	request.Character = owner.ID
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "training", request); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("the training receipt was reused on a different character: %v", err)
	}
	before, err := s.characterGrowth(ctx, owner.AccountID, owner.ID)
	if err != nil || before.Experience != 0 || before.ExperienceMaterials[0].Quantity != 0 {
		t.Fatalf("the shared backpack or the protagonist's experience changed incorrectly: %+v, %v", before, err)
	}
}

func TestPostgresGrowthChangeFailureRollsBackUpgrade(t *testing.T) {
	store := testStore(t)
	s, player, _ := progressionFixture(t, store)
	ctx := t.Context()
	if _, err := backend.InTx(ctx, store, func(tx *sql.Tx) (struct{}, error) {
		if _, err := roles.WriteLevelsTx(ctx, tx, player, leveling.Progress{Level: 9}); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, combat.WriteHealthTx(ctx, tx, player.AccountID, player.ID, 60)
	}); err != nil {
		t.Fatal(err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	cost := assets.ItemStack{Key: "character-exp-large", Quantity: 2}
	if err := bag.CreditReward(ctx, player.ID, "test", "cap-training", assets.WalletAmounts{assets.GoldCurrency: 100}, cost); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `ALTER TABLE asset_deliveries ADD CONSTRAINT reject_growth_change
		CHECK (source<>'growth-change' OR receipt_id<>'cap-training') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	upgrade := growthRequest{Character: player.ID, Operation: "experience", Materials: []assets.ItemStack{cost}}
	var applyErr error
	func() {
		defer func() {
			if _, err := store.DB().ExecContext(context.WithoutCancel(ctx), `ALTER TABLE asset_deliveries DROP CONSTRAINT reject_growth_change`); err != nil {
				t.Error(err)
			}
		}()
		_, applyErr = s.mutateGrowth(ctx, player.AccountID, "cap-training", upgrade)
	}()
	var state interface{ SQLState() string }
	if !errors.As(applyErr, &state) || state.SQLState() != "23514" {
		t.Fatalf("expected the database to reject the change delivery: %v", applyErr)
	}
	before, err := s.characterGrowth(ctx, player.AccountID, player.ID)
	if err != nil || before.Level != 9 || !slices.ContainsFunc(before.ExperienceMaterials, func(item growthMaterial) bool {
		return item.Key == cost.Key && item.Quantity == cost.Quantity
	}) {
		t.Fatalf("failed change delivery altered levels or materials: %+v (%v)", before, err)
	}
	health, err := combat.ReadHealth(ctx, store.DB(), player.AccountID, player.ID)
	if err != nil || health == nil || *health != 60 {
		t.Fatalf("failed change delivery altered health: %v (%v)", health, err)
	}
	gold, err := assets.ReadWallet(ctx, store.DB(), player.ID)
	if err != nil || gold[assets.GoldCurrency] != 100 {
		t.Fatalf("failed change delivery charged gold: %v (%v)", gold, err)
	}
	result, err := s.mutateGrowth(ctx, player.AccountID, "cap-training", upgrade)
	var after growthView
	if err != nil || json.Unmarshal(result, &after) != nil || after.Level != 10 || after.Change == nil {
		t.Fatalf("the rolled back request could not retry at the cap: %s (%v)", result, err)
	}
	health, err = combat.ReadHealth(ctx, store.DB(), player.AccountID, player.ID)
	if err != nil || health == nil || *health != after.Stats.MaxHealth {
		t.Fatalf("committed level up did not restore health: %v (%v)", health, err)
	}
}
