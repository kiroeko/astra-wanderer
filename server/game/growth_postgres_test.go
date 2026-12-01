package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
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
	templates, err := NewTemplateCatalog([]TemplateSpec{
		{Key: starter.Key, Name: starter.Name, Initial: starter.Initial},
		{Key: archer.Key, Name: archer.Name, Initial: archer.Initial,
			ProjectileActions: []uint32{exploration.ChargedArrowAction}, UnlockCost: &backend.ItemStack{Key: "forest-mark", Quantity: 2}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rules := DefaultGrowthRules()
	rules.ExperienceMaterials = append(rules.ExperienceMaterials, ExperienceMaterialSpec{Key: "forest-mark", Experience: 125})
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
	equipment := `{"slot":"weapon","item":"trail-blade"}`
	request("GET", path, stranger, "", "", 404, nil)
	request("POST", path+"/equipment", token, "before-drop", equipment, 409, nil)
	request("POST", path+"/acquire", token, "too-early", `{"template":"farshot"}`, 409, nil)
	const useMaterial = `{"item":"forest-mark","quantity":1}`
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
		if _, err := backend.InTx(ctx, store, func(tx *sql.Tx) (CollectionReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, account, character.ID)
			if err != nil {
				return CollectionReceipt{}, err
			}
			return service.claimCollectionTx(ctx, tx, lootLocation{worldID: world, mapKey: "expedition"}, profile.Profile, node, 1, true, nil)
		}); err != nil {
			t.Fatal(err)
		}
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
		request("POST", path+"/equipment", token, "equip", equipment, 500, nil)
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
	request("POST", path+"/equipment", token, "equip", equipment, 200, &grown)
	request("POST", path+"/equipment", token, "equip", equipment, 200, &replayed)
	if grown.Level != 1 || grown.Experience != 0 {
		t.Fatalf("collecting items automatically applied character experience: %+v", grown)
	}
	var materialRetry growthView
	request("POST", path+"/experience", token, "experience", useMaterial, 200, &grown)
	request("POST", path+"/experience", token, "experience", useMaterial, 200, &materialRetry)
	request("POST", path+"/experience", token, "experience", `{"item":"forest-mark","quantity":2}`, 409, nil)
	if materialRetry.Experience != grown.Experience || materialRetry.Level != grown.Level {
		t.Fatalf("experience material replay changed the result: %+v", materialRetry)
	}
	if grown.Level != 2 || grown.Experience != 125 || grown.Stats.MaxHealth != 205 || grown.Stats.AttackDamage != 16 ||
		grown.Stats.RangedDamageBonus != 6 || len(grown.Equipment) != 1 || len(replayed.Equipment) != 1 ||
		grown.Equipment[0].InstanceID == "" || grown.Equipment[0].InstanceID != replayed.Equipment[0].InstanceID {
		t.Fatalf("incorrect growth or replay: %+v / %+v", grown, replayed)
	}
	if err := store.SaveCharacter(ctx, account, character.ID, character.Revision, character.Save.Data); !errors.Is(err, backend.ErrConflict) {
		t.Fatalf("stale checkpoint could overwrite growth: %v", err)
	}
	request("POST", path+"/equipment", token, "equip", `{"slot":"weapon","item":""}`, 409, nil)
	assertProfile := func(id string, expectedDamage, expectedRanged int32, hasCharged bool) {
		t.Helper()
		current, err := store.Character(ctx, account, id)
		if err != nil {
			t.Fatal(err)
		}
		admit := PersonalPositionAdmission(service.templates, rules)
		data, err := admit(current.Profile, nil)
		var profile combat.PlayerProfile
		if err != nil || json.Unmarshal(data, &profile) != nil || profile.Validate() != nil || profile.Attributes.Damage == nil ||
			*profile.Attributes.Damage != expectedDamage || profile.RangedDamageBonus != expectedRanged ||
			slices.Contains(profile.ProjectileActions, exploration.ChargedArrowAction) != hasCharged ||
			!strings.Contains(string(current.Save.Data), `"kept"`) {
			t.Fatalf("wrong effective combat admission: %s, %v", data, err)
		}
	}
	assertProfile(character.ID, 16, 6, false)
	request("POST", path+"/equipment", token, "unequip", `{"slot":"weapon","item":""}`, 200, &grown)
	if grown.Stats.AttackDamage != 11 || len(grown.Equipment) != 0 {
		t.Fatalf("unequip changed earned level or left attack bonus: %+v", grown)
	}
	request("POST", path+"/equipment", token, "reequip", equipment, 200, &grown)
	if len(grown.Equipment) != 1 || grown.Equipment[0].InstanceID != replayed.Equipment[0].InstanceID {
		t.Fatalf("equipping the owned item did not preserve its instance: %+v", grown)
	}
	var first, retry, duplicate acquisitionReceipt
	request("POST", path+"/acquire", token, "acquire", `{"template":"farshot"}`, 200, &first)
	request("POST", path+"/acquire", token, "acquire", `{"template":"farshot"}`, 200, &retry)
	request("POST", path+"/acquire", token, "refine", `{"template":"farshot"}`, 200, &duplicate)
	if !first.Created || first != retry || duplicate.Created || duplicate.CharacterID != first.CharacterID || duplicate.Refinement != 1 {
		t.Fatalf("role acquisition did not create then refine one instance: %+v, %+v, %+v", first, retry, duplicate)
	}
	assertProfile(first.CharacterID, 12, 2, true)
	request("POST", path+"/acquire", token, "no-material", `{"template":"farshot"}`, 409, nil)
	var inventory, spendCount, spent int
	if err := store.DB().QueryRowContext(ctx, `SELECT (SELECT sum(quantity) FROM item_stacks WHERE character_id=$1), count(*), -sum(item_delta)
		FROM asset_ledger WHERE character_id=$1 AND source='growth'`, character.ID).Scan(&inventory, &spendCount, &spent); err != nil || inventory != 0 || spendCount != 4 || spent != 6 {
		t.Fatalf("materials were not consumed exactly once: inventory=%d, writes=%d, total=%d, %v", inventory, spendCount, spent, err)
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
	request := growthRequest{Character: learner.ID, Operation: "experience", Item: "forest-supply", Quantity: 1}
	if _, err := s.mutateGrowth(ctx, owner.AccountID, "training", request); !errors.Is(err, errGrowthMaterial) {
		t.Fatalf("experience was granted without a confirmed material: %v", err)
	}
	node, found := s.layouts[save.WorldMode].CollectionNode("camp-supply")
	if !found {
		t.Fatal("missing forest supplies")
	}
	_, err = backend.InTx(ctx, store, func(tx *sql.Tx) (CollectionReceipt, error) {
		return s.claimCollectionTx(ctx, tx, lootLocation{worldID: save.WorldID, mapKey: save.WorldMode}, owner, node, 1, true, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := s.mutateGrowth(ctx, owner.AccountID, "training", request)
		var learned growthView
		if err != nil || json.Unmarshal(result, &learned) != nil || learned.CharacterID != learner.ID || learned.Experience != 25 {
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
