package game

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestAchievementCatalogRequiresOneConditionAndReward(t *testing.T) {
	reward := []assets.ItemStack{{Key: "token", Quantity: 1}}
	valid := ObjectiveDefinition{Key: "rank", Name: "Rank", Kind: objectiveAchievement, Stat: objectivePlayerLevel, Target: 5, Reward: reward}
	if _, err := (PlayerStart{}).WithObjectives([]ObjectiveDefinition{valid}, nil); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ObjectiveDefinition){
		func(rule *ObjectiveDefinition) { rule.Event = objectiveGuardDefeat },
		func(rule *ObjectiveDefinition) { rule.Stat = "" },
		func(rule *ObjectiveDefinition) { rule.Reward = nil },
		func(rule *ObjectiveDefinition) { rule.Reward = append(slices.Clone(reward), reward[0]) },
		func(rule *ObjectiveDefinition) { rule.Target = maxPlayerLevel + 1 },
	} {
		rule := valid
		change(&rule)
		if _, err := (PlayerStart{}).WithObjectives([]ObjectiveDefinition{rule}, nil); err == nil {
			t.Fatalf("invalid achievement rule was accepted: %+v", rule)
		}
	}
}

func TestPostgresAchievementClaimsAreAtomicAndReplayable(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	_, visitor, _ := progressionFixture(t, store)
	ctx := t.Context()
	user := fixtureGameSession(t, store, player.AccountID).Identity
	other := fixtureGameSession(t, store, visitor.AccountID).Identity
	alt, err := store.CreateCharacter(ctx, player.AccountID, "Second fighter", player.Template, player.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	spawns := s.layouts[save.WorldMode].GuardSpawnKeys
	defeat := objectiveEvent{Kind: objectiveGuardDefeat, Map: save.WorldMode, Source: spawns[0], Key: "first",
		At: time.Now(), Account: player.AccountID, Characters: []string{player.ID, alt.ID}}
	record := func(event objectiveEvent) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, s.objectives.record(ctx, tx, event)
		}); err != nil {
			t.Fatal(err)
		}
	}
	record(defeat)
	record(defeat)
	unrelated := defeat
	unrelated.Key, unrelated.Source = "elsewhere", spawns[1]
	record(unrelated)

	reward := []assets.ItemStack{{Key: "achievement-token", Quantity: 2}, {Key: "achievement-crystal", Quantity: 1}}
	start := PlayerStart{mode: save.WorldMode, quests: s.quests}
	start, err = start.WithObjectives([]ObjectiveDefinition{
		{Key: "patrol", Name: "Patrol", Kind: objectiveAchievement, Event: objectiveGuardDefeat,
			Map: save.WorldMode, Source: spawns[0], Target: 1, Reward: reward},
		{Key: "patrol-repeat", Name: "Second patrol", Kind: objectiveAchievement, Event: objectiveGuardDefeat,
			Map: save.WorldMode, Source: spawns[0], Target: 2, Reward: reward},
		{Key: "party", Name: "A growing party", Kind: objectiveAchievement, Stat: objectiveOwnedCharacters, Target: 2, Reward: reward},
		{Key: "rank-two", Name: "Rank two", Kind: objectiveAchievement, Stat: objectivePlayerLevel, Target: 2, Reward: reward},
		{Key: "pass", Name: "Pass progress", Kind: objectiveBattlePass, Event: objectiveGuardDefeat, Target: 1},
	}, s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	s.objectives = start.objectives
	assertProgress := func(account, key, status string, count int) {
		t.Helper()
		views, err := s.playerObjectiveViews(ctx, account, true)
		if err != nil || len(views) != 4 {
			t.Fatalf("wrong achievement list: %+v (%v)", views, err)
		}
		index := slices.IndexFunc(views, func(view objectiveView) bool { return view.Key == key })
		if index < 0 || views[index].Status != status || views[index].Count != count {
			t.Fatalf("%s expected %s at %d: %+v", key, status, count, views)
		}
	}
	assertProgress(user.ID, "patrol", achievementClaimable, 1)
	assertProgress(user.ID, "patrol-repeat", achievementInProgress, 1)
	assertProgress(user.ID, "party", achievementClaimable, 2)
	assertProgress(user.ID, "rank-two", achievementInProgress, 1)
	assertProgress(other.ID, "patrol", achievementInProgress, 0)
	activity := Activity{ActivityRule: ActivityRule{Dungeon: &DungeonRule{Unlock: &DungeonUnlock{Objective: "patrol"}}}}
	if allowed, err := s.dungeonUnlocked(ctx, store.DB(), activity, user.ID); err != nil || !allowed {
		t.Fatalf("a retrospective achievement did not unlock its dungeon: %t (%v)", allowed, err)
	}

	claim := func(user identity.Identity, key string) (AchievementClaimReceipt, error) {
		req := httptest.NewRequest(http.MethodPost, "/v1/player-save/achievements/"+key+"/claim", nil).WithContext(ctx)
		req.SetPathValue("achievement", key)
		out := httptest.NewRecorder()
		var receipt AchievementClaimReceipt
		if err := s.claimAchievement(out, req, user); err != nil {
			return receipt, err
		}
		err := json.Unmarshal(out.Body.Bytes(), &receipt)
		return receipt, err
	}
	if _, err := claim(other, "patrol"); !errors.Is(err, errAchievementLocked) {
		t.Fatalf("another account could claim this progress: %v", err)
	}
	if _, err := claim(user, "pass"); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("the battle pass is not an achievement: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: reward[1].Key, Quantity: assets.MaxWalletBalance}
	if err := bag.CreditReward(ctx, player.ID, "fixture", "full", nil, full); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(user, "patrol"); !errors.Is(err, errAchievementCapacity) {
		t.Fatalf("expected a failure crediting the second reward: %v", err)
	}
	assertInventory := func(want int64, ledger int) {
		t.Helper()
		for _, character := range []string{player.ID, alt.ID} {
			quantity, err := assets.ReadItemQuantity(ctx, store.DB(), character, reward[0].Key)
			if err != nil || character == player.ID && quantity != want || character == alt.ID && quantity != 0 {
				t.Fatalf("unexpected inventory for %s: %d (%v)", character, quantity, err)
			}
		}
		var actual int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM asset_ledger
			WHERE character_id=$1 AND source='achievement'`, player.ID).Scan(&actual); err != nil || actual != ledger {
			t.Fatalf("unexpected number of achievement ledger entries: %d (%v)", actual, err)
		}
	}
	assertInventory(0, 0)
	assertProgress(user.ID, "patrol", achievementClaimable, 1)
	if spent, err := bag.Spend(ctx, player.ID, "fixture", "make-room", nil, reward[1]); err != nil || !spent {
		t.Fatalf("make room for achievement: %t (%v)", spent, err)
	}
	startClaims := make(chan struct{})
	var group sync.WaitGroup
	var receipts [6]AchievementClaimReceipt
	var failures [6]error
	for i := range receipts {
		group.Go(func() {
			<-startClaims
			receipts[i], failures[i] = claim(user, "patrol")
		})
	}
	close(startClaims)
	group.Wait()
	checkReceipt := func(got AchievementClaimReceipt, err error) {
		t.Helper()
		if err != nil || got.Key != "patrol" || !slices.Equal(got.Reward, reward) ||
			got.ClaimedAt.IsZero() || !got.ClaimedAt.Equal(receipts[0].ClaimedAt) {
			t.Fatalf("claim changed the original receipt: %+v (%v)", got, err)
		}
	}
	for i, got := range receipts {
		checkReceipt(got, failures[i])
	}
	assertInventory(2, 2)
	assertProgress(user.ID, "patrol", achievementClaimed, 1)
	changed := cloneObjectives(s.objectives)
	index := slices.IndexFunc(changed, func(rule ObjectiveDefinition) bool { return rule.Key == "patrol" })
	changed[index].Reward[0].Quantity = 10
	s.objectives = changed
	checkReceipt(claim(user, "patrol"))

	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		writer, err := lockPlayerBackpack(ctx, tx, player.AccountID)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, s.applyPlayerExperience(ctx, tx, writer, player.AccountID, "rank", s.progression.ExperienceThresholds[1], 0)
	}); err != nil {
		t.Fatal(err)
	}
	assertProgress(user.ID, "rank-two", achievementClaimable, 2)
	if tally, err := readObjectiveTally(ctx, store.DB(), user.ID, "rank-two"); err != nil || tally.CompletedAt == nil {
		t.Fatalf("level unlock failed to persist with XP: %+v (%v)", tally, err)
	}
	archive, err := store.ExportAccount(ctx, user.ID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := start.PrepareAccountImportData(archive.GameData, []string{player.ID, alt.ID})
	if err != nil || plan.Apply == nil {
		t.Fatalf("current player archive could not be restored: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, plan.Apply(ctx, tx, user.ID, map[string]string{player.ID: player.ID, alt.ID: alt.ID})
	}); err != nil {
		t.Fatal(err)
	}
	record(defeat)
	assertProgress(user.ID, "patrol-repeat", achievementInProgress, 1)
	checkReceipt(claim(user, "patrol"))
	assertInventory(2, 2)
}
