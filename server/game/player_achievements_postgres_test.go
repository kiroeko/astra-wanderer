package game

import (
	"database/sql"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/dungeons"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/progression"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestAchievementCatalogRequiresOneConditionAndReward(t *testing.T) {
	reward := []assets.ItemStack{{Key: "token", Quantity: 1}}
	valid := objectives.Definition{Key: "rank", Name: "Rank", Kind: objectives.Achievement, Stat: objectives.PlayerLevel, Target: 5, Reward: reward}
	if _, err := (PlayerStart{}).WithObjectives([]objectives.Definition{valid}, nil); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*objectives.Definition){
		func(rule *objectives.Definition) { rule.Event = objectives.GuardDefeat },
		func(rule *objectives.Definition) { rule.Stat = "" },
		func(rule *objectives.Definition) { rule.Reward = nil },
		func(rule *objectives.Definition) { rule.Reward = append(slices.Clone(reward), reward[0]) },
		func(rule *objectives.Definition) { rule.Target = progression.MaxPlayerLevel + 1 },
		func(rule *objectives.Definition) { rule.MinPlayerLevel = 2 },
	} {
		rule := valid
		change(&rule)
		if _, err := (PlayerStart{}).WithObjectives([]objectives.Definition{rule}, nil); err == nil {
			t.Fatalf("invalid achievement rule was accepted: %+v", rule)
		}
	}
}

func TestPostgresAchievementLevelGateUsesEventOccurrence(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	user := fixtureGameSession(t, store, player.AccountID).Identity
	start := time.Now().Add(-time.Minute)
	end := time.Now().Add(time.Second)
	const key = "level-gated-patrol"
	definition := objectives.Definition{Key: key, Name: "Level-gated patrol", Kind: objectives.Achievement, Event: objectives.GuardDefeat,
		Map: save.WorldMode, Target: 2, MinPlayerLevel: 3, StartsAt: &start, EndsAt: &end,
		Reward: []assets.ItemStack{{Key: "patrol-token", Quantity: 1}}}
	configured, err := (PlayerStart{mode: save.WorldMode, quests: s.quests}).WithObjectives([]objectives.Definition{definition}, s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	s.objectives = configured.objectives
	view := func() objectives.View {
		t.Helper()
		views, err := s.objectives.Views(ctx, store.DB(), player.AccountID, true, s.readObjectiveState)
		if err != nil || len(views) != 1 {
			t.Fatalf("expected the timed achievement, got %+v (%v)", views, err)
		}
		return views[0]
	}
	if before := view(); before.Active || before.Count != 0 {
		t.Fatalf("achievement opened below its level requirement: %+v", before)
	}
	milestone, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (progression.LevelMilestone, error) {
		if _, err := s.applyPlayerExperience(ctx, tx, player.AccountID, s.progression.ExperienceThresholds[2], 0); err != nil {
			return progression.LevelMilestone{}, err
		}
		levels, err := progression.ReadLevelMilestones(ctx, tx, player.AccountID)
		if err != nil {
			return progression.LevelMilestone{}, err
		}
		if len(levels) != 1 || levels[0].Level != 3 {
			return progression.LevelMilestone{}, errors.New("level-up did not record its milestone")
		}
		return levels[0], nil
	})
	if err != nil || !milestone.ReachedAt.Before(end) {
		t.Fatalf("invalid qualification time: %+v (%v)", milestone, err)
	}
	record := func(id string, at time.Time) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, s.objectives.RecordTx(ctx, tx, objectives.Event{Kind: objectives.GuardDefeat, Map: save.WorldMode,
				Key: id, At: at, Account: player.AccountID})
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("delayed-before-level-up", milestone.ReachedAt.Add(-time.Millisecond))
	record("on-qualification", milestone.ReachedAt)
	record("on-qualification", milestone.ReachedAt)
	record("at-close", end)
	if current := view(); current.Count != 1 || current.Status != objectives.InProgress {
		t.Fatalf("gated event count includes ineligible or duplicate events: %+v", current)
	}
	if _, err := s.objectives.Claim(ctx, store.DB(), user, key, s.readObjectiveState); !errors.Is(err, objectives.ErrLocked) {
		t.Fatalf("claim before two qualifying events: %v", err)
	}
	// Let the activity close before delivering the last eligible event.
	time.Sleep(time.Until(end) + time.Millisecond)
	record("delayed-after-close", milestone.ReachedAt.Add(time.Microsecond))
	if closed := view(); closed.Active || closed.Count != 2 || closed.Status != objectives.Claimable {
		t.Fatalf("closed activity lost a valid occurrence or its claim: %+v", closed)
	}
	if receipt, err := s.objectives.Claim(ctx, store.DB(), user, key, s.readObjectiveState); err != nil || receipt.Key != key {
		t.Fatalf("claim after the activity closed: %+v (%v)", receipt, err)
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
	defeat := objectives.Event{Kind: objectives.GuardDefeat, Map: save.WorldMode, Source: spawns[0], Key: "first",
		At: time.Now(), Account: player.AccountID, Characters: []string{player.ID, alt.ID}}
	record := func(event objectives.Event) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, s.objectives.RecordTx(ctx, tx, event)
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
	start := PlayerStart{mode: save.WorldMode, quests: s.quests, progression: s.progression}
	start, err = start.WithObjectives([]objectives.Definition{
		{Key: "patrol", Name: "Patrol", Kind: objectives.Achievement, Event: objectives.GuardDefeat,
			Map: save.WorldMode, Source: spawns[0], Target: 1, Reward: reward},
		{Key: "patrol-repeat", Name: "Second patrol", Kind: objectives.Achievement, Event: objectives.GuardDefeat,
			Map: save.WorldMode, Source: spawns[0], Target: 2, Reward: reward},
		{Key: "party", Name: "A growing party", Kind: objectives.Achievement, Stat: objectives.OwnedCharacters, Target: 2, Reward: reward},
		{Key: "rank-two", Name: "Rank two", Kind: objectives.Achievement, Stat: objectives.PlayerLevel, Target: 2, Reward: reward},
		{Key: "pass", Name: "Pass progress", Kind: objectives.BattlePass, Event: objectives.GuardDefeat, Target: 1},
	}, s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	s.objectives = start.objectives
	assertProgress := func(account, key, status string, count int) {
		t.Helper()
		views, err := s.objectives.Views(ctx, store.DB(), account, true, s.readObjectiveState)
		if err != nil || len(views) != 4 {
			t.Fatalf("wrong achievement list: %+v (%v)", views, err)
		}
		index := slices.IndexFunc(views, func(view objectives.View) bool { return view.Key == key })
		if index < 0 || views[index].Status != status || views[index].Count != count {
			t.Fatalf("%s expected %s at %d: %+v", key, status, count, views)
		}
	}
	assertProgress(user.ID, "patrol", objectives.Claimable, 1)
	assertProgress(user.ID, "patrol-repeat", objectives.InProgress, 1)
	assertProgress(user.ID, "party", objectives.Claimable, 2)
	assertProgress(user.ID, "rank-two", objectives.InProgress, 1)
	assertProgress(other.ID, "patrol", objectives.InProgress, 0)
	activity := Activity{ActivityRule: ActivityRule{Dungeon: &dungeons.Rule{Unlock: &dungeons.Unlock{Objective: "patrol"}}}}
	if allowed, err := s.dungeonUnlocked(ctx, store.DB(), activity, user.ID); err != nil || !allowed {
		t.Fatalf("a retrospective achievement did not unlock its dungeon: %t (%v)", allowed, err)
	}

	claim := func(user identity.Identity, key string) (objectives.ClaimReceipt, error) {
		return s.objectives.Claim(ctx, store.DB(), user, key, s.readObjectiveState)
	}
	if _, err := claim(other, "patrol"); !errors.Is(err, objectives.ErrLocked) {
		t.Fatalf("another account could claim this progress: %v", err)
	}
	if _, err := claim(user, "pass"); !errors.Is(err, postgres.ErrNotFound) {
		t.Fatalf("the battle pass is not an achievement: %v", err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: reward[1].Key, Quantity: assets.StackLimit}
	if err := bag.CreditReward(ctx, player.ID, "fixture", "full", nil, full); err != nil {
		t.Fatal(err)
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
	assertProgress(user.ID, "patrol", objectives.Claimable, 1)
	startClaims := make(chan struct{})
	var group sync.WaitGroup
	var receipts [6]objectives.ClaimReceipt
	var failures [6]error
	for i := range receipts {
		group.Go(func() {
			<-startClaims
			receipts[i], failures[i] = claim(user, "patrol")
		})
	}
	close(startClaims)
	group.Wait()
	checkReceipt := func(got objectives.ClaimReceipt, err error) {
		t.Helper()
		if err != nil || got.Key != "patrol" || len(got.Reward) != 0 ||
			len(got.Mail) != 1 || len(receipts[0].Mail) != 1 || got.Mail[0].ID != receipts[0].Mail[0].ID ||
			len(got.Mail[0].Attachments) != 2 || got.Mail[0].Attachments[0].Key != reward[0].Key || got.Mail[0].Attachments[1].Key != full.Key ||
			got.ClaimedAt.IsZero() || !got.ClaimedAt.Equal(receipts[0].ClaimedAt) {
			t.Fatalf("claim changed the original receipt: %+v (%v)", got, err)
		}
	}
	for i, got := range receipts {
		checkReceipt(got, failures[i])
	}
	assertInventory(0, 0)
	assertProgress(user.ID, "patrol", objectives.Claimed, 1)
	changed := s.objectives.Definitions()
	index := slices.IndexFunc(changed, func(rule objectives.Definition) bool { return rule.Key == "patrol" })
	changed[index].Reward[0].Quantity = 10
	updated, err := start.WithObjectives(changed, s.layouts)
	if err != nil {
		t.Fatal(err)
	}
	s.objectives = updated.objectives
	checkReceipt(claim(user, "patrol"))

	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, s.awardPlayerExperience(ctx, tx, player.AccountID, "rank", s.progression.ExperienceThresholds[1])
	}); err != nil {
		t.Fatal(err)
	}
	assertProgress(user.ID, "rank-two", objectives.Claimable, 2)
	if tallies, err := objectives.ReadTallies(ctx, store.DB(), user.ID); err != nil ||
		!slices.ContainsFunc(tallies, func(tally objectives.Tally) bool { return tally.Key == "rank-two" && tally.CompletedAt != nil }) {
		t.Fatalf("level unlock failed to persist with XP: %+v (%v)", tallies, err)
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
	assertProgress(user.ID, "patrol-repeat", objectives.InProgress, 1)
	checkReceipt(claim(user, "patrol"))
	assertInventory(0, 0)
}
