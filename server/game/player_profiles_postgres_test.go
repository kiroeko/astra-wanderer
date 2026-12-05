package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresPublicPlayerProfileAndRenamePolicy(t *testing.T) {
	store := testStore(t)
	s, owner, _ := progressionFixture(t, store)
	_, visitor, _ := progressionFixture(t, store)
	ctx := t.Context()
	s.profiles.Cosmetics["frame"] = []string{"trial-frame"}
	me := fixtureGameSession(t, store, owner.AccountID)
	guest := fixtureGameSession(t, store, visitor.AccountID)
	admin, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()),
		DisplayName: "Profile administrator", Password: rand.Text()}, identity.Admin)
	if err != nil {
		t.Fatal(err)
	}
	operator, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (identity.Session, error) {
		return identity.IssueSession(ctx, tx, identity.Identity{Account: admin, Scope: "operator", SessionID: rand.Text()}, "")
	})
	if err != nil {
		t.Fatal(err)
	}
	api, err := backend.NewAPI(store, &backend.Rooms{}, backend.APIOptions{Templates: s.templates.Public(),
		UpdatePlayerDisplayName: s.RenamePlayerTx})
	if err != nil {
		t.Fatal(err)
	}
	profile.RegisterRoutes(api.Protect, store.DB(), s.profiles, s.describeShowcasedCharacter)
	s.RegisterProfileOperators(api.ProtectOperator)
	request := func(method, path, token, key, payload string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, w.Code, status, w.Body.String())
		}
		return w.Body.Bytes()
	}
	const mine = "/v1/player-save/profile"
	public := "/v1/player-profiles/" + owner.AccountID
	var initialized profile.View
	if err := json.Unmarshal(request(http.MethodGet, mine, me.AccessToken, "", "", 200), &initialized); err != nil ||
		initialized.Avatar != "default-avatar" || initialized.Background != "default-background" ||
		len(initialized.Showcase) != 9 || len(initialized.Unlocked["avatar"]) != 1 {
		t.Fatalf("profile initialization failed: %+v (%v)", initialized, err)
	}
	request(http.MethodPatch, mine, me.AccessToken, "", `{"frame":"trial-frame"}`, 400)
	request(http.MethodPatch, mine, me.AccessToken, "", fmt.Sprintf(`{"showcase":[%q]}`, visitor.ID), 409)
	adminPath := "/v1/admin/accounts/" + owner.AccountID + "/player-profile"
	request(http.MethodPut, adminPath+"/cosmetics/frame/trial-frame", operator.AccessToken, "grant-frame", `{"reason":"test reward"}`, 200)
	ninth := make([]string, 9)
	ninth[8] = owner.ID
	entries, err := json.Marshal(ninth)
	if err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"frame":"trial-frame","signature":"Hello","birthday":{"month":2,"day":29},"showcase":%s}`, entries)
	request(http.MethodPatch, mine, me.AccessToken, "", data, 200)
	request(http.MethodPatch, mine, me.AccessToken, "", `{"birthday":{"month":3,"day":1}}`, 409)
	visible := request(http.MethodGet, public, guest.AccessToken, "", "", 200)
	var card profile.Card
	if err := json.Unmarshal(visible, &card); err != nil || len(card.Showcase) != 9 || card.Showcase[8] != owner.ID ||
		card.Birthday == nil || card.Birthday.Day != 29 || card.Frame != "trial-frame" {
		t.Fatalf("unexpected public card: %s (%v)", visible, err)
	}
	for _, field := range []string{`"email"`, `"username"`, `"unlocked"`} {
		if strings.Contains(string(visible), field) {
			t.Fatalf("public card exposed %s", field)
		}
	}
	request(http.MethodGet, public+"/showcase/"+owner.ID, guest.AccessToken, "", "", 200)
	request(http.MethodGet, public+"/showcase/"+visitor.ID, guest.AccessToken, "", "", 404)
	request(http.MethodPut, adminPath+"/signature-reset", operator.AccessToken, "reset-signature", `{"reason":"test moderation"}`, 200)

	const change = `{"display_name":"Same name allowed","revision":"1"}`
	request(http.MethodPatch, "/v1/accounts/me", me.AccessToken, "", change, 400)
	request(http.MethodPatch, "/v1/accounts/me", me.AccessToken, "rename", change, 409)
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	start, err := (PlayerStart{profiles: s.profiles}).WithInventory(nil, s.growth)
	if err != nil {
		t.Fatal(err)
	}
	if err := start.PrepareInventory(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "fixture", "rename-cards-blocked", nil,
		assets.ItemStack{Key: s.profiles.RenameItem, Quantity: 2}); !errors.Is(err, assets.ErrInvalid) {
		t.Fatalf("trial allowed issuing an unavailable name change item: %v", err)
	}
	start.profiles.DistributeRenameItem = true
	if err := start.PrepareInventory(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
	if err := bag.CreditReward(ctx, owner.ID, "fixture", "rename-cards", nil, assets.ItemStack{Key: s.profiles.RenameItem, Quantity: 2}); err != nil {
		t.Fatal(err)
	}
	start.profiles.DistributeRenameItem = false
	if err := start.PrepareInventory(ctx, store.DB()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		request(http.MethodPatch, "/v1/accounts/me", me.AccessToken, "rename", change, 200)
	}
	request(http.MethodPatch, "/v1/accounts/me", me.AccessToken, "rename", `{"display_name":"Another name","revision":"1"}`, 409)
	var left int64
	if err := store.DB().QueryRowContext(ctx, "SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key=$2",
		owner.ID, s.profiles.RenameItem).Scan(&left); err != nil || left != 1 {
		t.Fatalf("retry consumed more than one name change item: %d (%v)", left, err)
	}
	visible = request(http.MethodGet, public, guest.AccessToken, "", "", 200)
	if err := json.Unmarshal(visible, &card); err != nil || card.DisplayName != "Same name allowed" || card.Signature != "" {
		t.Fatalf("public card missed committed moderation or rename: %s (%v)", visible, err)
	}
}
