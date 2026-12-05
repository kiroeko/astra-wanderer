package game

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/scene"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func questAttemptForTest(t *testing.T, ctx context.Context, db quests.RowReader, account, quest string) int64 {
	t.Helper()
	cursor, err := quests.ReadCursor(ctx, db, account, quest)
	if err != nil && !postgres.IsMissing(err) {
		t.Fatal(err)
	}
	return cursor.Attempt
}

func TestPostgresBoundedWorldQuestKeepsARevivalDestination(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	mode := save.WorldMode
	layout := *s.layouts[mode]
	layout.RevivalPoints = nil
	start, err := NewPlayerStart(s.templates, player.Template, layout)
	if err != nil {
		t.Fatal(err)
	}
	spawn := layout.StartPosition()
	quest := quests.Definition{Key: "bounded-revival", Kind: "side", Name: "Bounded revival",
		Entry: &quests.Entry{Trigger: quests.EnterOnAccept},
		Area: &quests.Area{Mode: mode, Bounds: combat.ActivityBounds{
			Min: combat.SpawnPosition{X: spawn.X - 300, Z: spawn.Z - 300},
			Max: combat.SpawnPosition{X: spawn.X + 300, Z: spawn.Z + 300},
		}},
		Steps: []quests.Step{{Key: "arrive", Text: "Find camp", Mode: mode, Reach: &quests.Reach{Position: spawn, Radius: 100}}},
	}
	content := append(slices.Clone(start.quests), quest)
	if _, err := start.WithQuests(content, map[string]*exploration.Layout{mode: &layout}); err == nil ||
		!strings.Contains(err.Error(), "bounded-revival") || !strings.Contains(err.Error(), "beacon") {
		t.Fatalf("a restricted quest without any viable beacon passed validation: %v", err)
	}
	layout, err = layout.WithStartingBeacon()
	if err != nil {
		t.Fatal(err)
	}
	provided := map[string]*exploration.Layout{mode: &layout}
	start, err = start.WithQuests(content, provided)
	if err != nil {
		t.Fatal(err)
	}
	s.quests, s.layouts = start.quests, provided
	member := RoomObservation{ID: "home", Mode: mode, WorldID: save.WorldID, Owner: player.AccountID, Personal: true, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{ID: 1, X: spawn.X, Z: spawn.Z}, &combat.View{Health: 100})}
	_, err = postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		view, policy, err := s.changeRoomQuestTx(ctx, tx, player.AccountID, "", enterQuest, member, quest, "", 0)
		if err != nil || view.Status != "entered" || policy.Bounds == nil {
			t.Fatalf("bounded quest was not projected: %+v %+v (%v)", view, policy, err)
		}
		member.Actor = combat.WithView(member.Actor, &combat.View{Health: 0})
		target, err := s.revivalDestination(ctx, tx, player.AccountID, member)
		if err != nil || target.mapKey != mode || target.point.SpatialPoint() != spawn {
			t.Fatalf("active quest did not have its local beacon: %+v (%v)", target, err)
		}
		var dead int32
		formation := combat.FormationAdmission{Active: player.ID, Members: []combat.FormationMember{
			{ID: player.ID, Template: player.Template, Profile: combat.PlayerProfile{Health: &dead}},
		}}
		var restore combat.PlayerProfile
		if err := s.restoreDefeatedAdmission(ctx, tx, directory.RoomView{Owner: player.AccountID, WorldID: save.WorldID,
			CreateRoom: directory.CreateRoom{Mode: mode, Personal: true}}, player.AccountID, save, &restore, &formation); err != nil {
			return struct{}{}, err
		}
		fighter := formation.Members[0].Profile
		if restore.Spawn == nil || restore.Spawn.X != spawn.X || restore.Spawn.Z != spawn.Z ||
			fighter.Health == nil || *fighter.Health <= 0 {
			t.Fatalf("reentry lost the bounded task's revival: %+v %+v", restore, fighter)
		}
		other := layout
		other.Key, other.Parent = "annex", mode
		s.layouts[other.Key] = &other
		beacon, _ := other.StartingBeacon()
		if _, err := tx.ExecContext(ctx, `INSERT INTO player_revival_visits(world_id,account_id,map_key,point_key,visited_at)
			VALUES($1,$2,$3,$4,statement_timestamp())`, save.WorldID, player.AccountID, other.Key, beacon.Key); err != nil {
			return struct{}{}, err
		}
		if fallback, err := s.worldRevivalDestination(ctx, tx, player.AccountID, player.AccountID,
			scene.MainWorld{ID: save.WorldID, Mode: mode}); err != nil || fallback.mapKey != other.Key {
			t.Fatalf("fixture does not have a more recent beacon on the other map: %+v (%v)", fallback, err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO player_character_vitals(character_id,health) VALUES($1,0)`, player.ID)
		return struct{}{}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	resumed, err := s.resumeDefeatedWorld(ctx, player.AccountID, save, mode)
	if err != nil || resumed != mode {
		t.Fatalf("signing in after defeat selected the general world beacon over the task's map: %s (%v)", resumed, err)
	}
}

func TestPostgresQuestCharacterConversionDeliversOneReward(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	template, _ := s.templates.Lookup(player.Template)
	quest := quests.Definition{Key: "repeat-companion", Kind: "side", Name: "Repeat companion",
		Entry:  &quests.Entry{Trigger: quests.EnterOnAccept},
		Reward: &quests.Reward{CharacterTemplate: template.Key, Items: []assets.ItemStack{{Key: "quest-ore", Quantity: 2}}},
		Steps: []quests.Step{{Key: "arrive", Text: "Arrive at camp", Mode: save.WorldMode,
			Reach: &quests.Reach{Position: spatial.Point(save.Position), Radius: 100}}},
	}
	s.quests = append(s.quests, quest)
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: template.ConstellationMaterial, Quantity: assets.StackLimit}
	if err := bag.CreditReward(ctx, player.ID, "fixture", quest.Key, nil, full); err != nil {
		t.Fatal(err)
	}
	member := RoomObservation{ID: "home", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true, Owner: player.AccountID,
		HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X, Y: save.Position.Y, Z: save.Position.Z},
			&combat.View{Health: 100})}
	run := func(action questAction, attempt int64) quests.View {
		t.Helper()
		result, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := s.changeRoomQuestTx(ctx, tx, player.AccountID, "arrive", action, member, quest, "", attempt)
			return view, err
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	start := run(enterQuest, 0)
	complete := run(completeQuestStep, start.Attempt)
	receipt := complete.RewardReceipt
	if receipt == nil || receipt.Character == nil || receipt.Character.CopiesReceived != 2 || len(receipt.Items) != 0 ||
		len(receipt.Mail) != 1 || len(receipt.Mail[0].Attachments) != 2 {
		t.Fatalf("quest split the converted and authored assets: %+v", receipt)
	}
	if replay := run(completeQuestStep, start.Attempt); !reflect.DeepEqual(replay.RewardReceipt, receipt) {
		t.Fatalf("replaying the quest changed its combined receipt: %+v", replay.RewardReceipt)
	}
	if quantity, err := assets.ReadItemQuantity(ctx, store.DB(), player.ID, "quest-ore"); err != nil || quantity != 0 {
		t.Fatalf("a mailed quest reward also entered stock: %d (%v)", quantity, err)
	}
	overflow := s.growth.DuplicateOverflow
	if err := bag.CreditReward(ctx, player.ID, "fixture", "full-draws", nil,
		assets.ItemStack{Key: overflow.DrawItem, Quantity: assets.StackLimit}); err != nil {
		t.Fatal(err)
	}
	for copy := int64(3); copy <= 8; copy++ {
		quest.Key = fmt.Sprintf("repeat-companion-%d", copy)
		s.quests = append(s.quests, quest)
		joined := run(enterQuest, 0)
		completed := run(completeQuestStep, joined.Attempt)
		reward := completed.RewardReceipt
		if reward == nil || reward.Character == nil || reward.Character.CopiesReceived != copy || len(reward.Items) != 0 {
			t.Fatalf("copy %d did not convert into one mailed reward: %+v", copy, reward)
		}
		if copy == 8 {
			if len(reward.Mail) != 2 {
				t.Fatalf("the draw refund and points were not separated by attachment expiry: %+v", reward)
			}
			temporary, permanent := reward.Mail[0], reward.Mail[1]
			if temporary.ExpiresAt == nil {
				temporary, permanent = permanent, temporary
			}
			if temporary.ExpiresAt == nil || permanent.ExpiresAt != nil || len(permanent.Attachments) != 1 ||
				permanent.Attachments[0].Key != overflow.Currency || permanent.Attachments[0].Quantity != uint64(overflow.Points) ||
				len(temporary.Attachments) != 2 {
				t.Fatalf("draw refund and points did not follow the common attachment rules: %+v", reward)
			}
		}
	}
}

func TestPostgresQuestMainExplicitRestart(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	user := fixtureGameSession(t, store, player.AccountID).Identity
	quest, _ := s.quests.Find("npc-test")
	member := RoomObservation{ID: "home", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true,
		Owner: player.AccountID, HasActor: true, Actor: combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X,
			Y: save.Position.Y, Z: save.Position.Z}, &combat.View{Health: 100, MaxHealth: 100})}
	act := func(action questAction, step string, attempt int64, want error) quests.View {
		t.Helper()
		view, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := s.changeRoomQuestTx(ctx, tx, user.ID, step, action, member, quest, "npc-start", attempt)
			return view, err
		})
		if !errors.Is(err, want) {
			t.Fatalf("quest action %d at %s: got %v, want %v", action, step, err, want)
		}
		return view
	}
	first := act(enterQuest, "", 0, nil)
	act(startQuestDialogue, "first", first.Attempt, nil)
	act(completeQuestStep, "first", first.Attempt, nil)
	act(startQuestDialogue, "second", first.Attempt, nil)
	resume, err := s.playerSaveView(ctx, user.ID)
	if err != nil || resume.Dialogue == nil || resume.Dialogue.Node != "second" || resume.MainQuest.Attempt != first.Attempt {
		t.Fatalf("continuing lost the open dialogue: %+v (%v)", resume.Dialogue, err)
	}
	request := httptest.NewRequestWithContext(ctx, http.MethodDelete, "/", strings.NewReader(
		fmt.Sprintf(`{"character_id":%q,"attempt":%d}`, player.ID, first.Attempt)))
	request.SetPathValue("quest", quest.Key)
	if err := s.changeRoomQuest(httptest.NewRecorder(), request, user, exitQuest); !errors.Is(err, errQuestExitConfirmation) {
		t.Fatalf("unconfirmed exit: %v", err)
	}
	reset := act(exitQuest, "", first.Attempt, nil)
	if reset.Status != "accepted" || reset.Attempt <= first.Attempt || reset.Current.Key != "first" || reset.Playing {
		t.Fatalf("explicit exit did not reset the current run: %+v", reset)
	}
	act(enterQuest, "", 0, errQuestAttempt)
	act(enterQuest, "", reset.Attempt, nil)
	act(startQuestDialogue, "first", first.Attempt, errQuestAttempt)
	act(exitQuest, "", first.Attempt, errQuestAttempt)
	act(startQuestDialogue, "first", reset.Attempt, nil)
	if tutorial, err := quests.ReadCursor(ctx, store.DB(), user.ID, "first-steps"); err != nil || !tutorial.Completed {
		t.Fatalf("reset touched an earlier main quest: %+v (%v)", tutorial, err)
	}
}

func TestPostgresQuestRequirementsAndDirectReward(t *testing.T) {
	store := testStore(t)
	s, player, save := progressionFixture(t, store)
	ctx := t.Context()
	finishFixtureTutorial(t, store, player.AccountID)
	user := fixtureGameSession(t, store, player.AccountID).Identity
	specs := append(s.templates.Definitions(), roles.TemplateSpec{Key: "quest-companion", Name: "Quest companion",
		RequiresAcquisition: true, Initial: json.RawMessage(`{"level":1}`)})
	templates, err := roles.NewTemplateCatalog(specs)
	if err != nil {
		t.Fatal(err)
	}
	s.templates = templates
	const region, objective = "fixture-region", "giant-stone"
	quest := quests.Definition{Key: "region-reward", Kind: "side", Name: "Region reward", Entry: &quests.Entry{Trigger: quests.EnterOnAccept},
		Requirements: &quests.Requirements{MinPlayerLevel: 2, Regions: []quests.Region{{World: region}}},
		Reward: &quests.Reward{Currencies: assets.WalletAmounts{"silver": 7},
			Items:             []assets.ItemStack{{Key: "quest-page", Quantity: 2}, {Key: "quest-crystal", Quantity: 1}},
			CharacterTemplate: "quest-companion"},
		Steps: []quests.Step{{Key: "stone", Text: "Inspect the stone", Mode: save.WorldMode,
			Interaction: &exploration.DungeonInteraction{Key: objective, Position: spatial.Point(save.Position), Radius: 400}}}}
	s.quests = append(s.quests, quest)
	accept := func(want error) quests.View {
		t.Helper()
		request := httptest.NewRequestWithContext(ctx, http.MethodPut, "/", nil)
		request.SetPathValue("quest", quest.Key)
		response := httptest.NewRecorder()
		if err := s.changeQuestAcceptance(response, request, user); !errors.Is(err, want) {
			t.Fatalf("quest acceptance: %v, want %v", err, want)
		}
		var view quests.View
		if want == nil && json.NewDecoder(response.Body).Decode(&view) != nil {
			t.Fatal("missing accepted quest view")
		}
		return view
	}
	accept(quests.ErrLocked)
	if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET player_experience=$2 WHERE account_id=$1`,
		user.ID, s.progression.ExperienceThresholds[1]); err != nil {
		t.Fatal(err)
	}
	accept(quests.ErrLocked)
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
		return scene.UnlockMainWorldTx(ctx, tx, user.ID, region, save.Position)
	}); err != nil {
		t.Fatal(err)
	}
	accepted := accept(nil)
	if accepted.Status != "entered" || accepted.Attempt == 0 {
		t.Fatalf("immediate side quest did not enter: %+v", accepted)
	}
	actor := combat.WithView(netcode.ActorState{ID: 1, X: save.Position.X, Y: save.Position.Y, Z: save.Position.Z}, &combat.View{Health: 100})
	member := RoomObservation{ID: "home", WorldID: save.WorldID, Mode: save.WorldMode, Personal: true, HasActor: true, Actor: actor}
	abort := errors.New("abort after quest writes")
	complete := func(key string, rollback bool, want error) quests.View {
		t.Helper()
		view, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (quests.View, error) {
			view, _, err := s.changeRoomQuestTx(ctx, tx, user.ID, quest.Steps[0].Key, completeQuestStep, member, quest, key, accepted.Attempt)
			if err == nil && rollback {
				err = abort
			}
			return view, err
		})
		if !errors.Is(err, want) {
			t.Fatalf("completing with %s: %v, want %v", key, err, want)
		}
		return view
	}
	complete("wrong-stone", false, errQuestObjective)
	complete(objective, true, abort)
	if cursor, err := quests.ReadCursor(ctx, store.DB(), user.ID, quest.Key); err != nil || cursor.Completed || cursor.RewardReceipt != nil {
		t.Fatalf("aborted completion left player progress: %+v (%v)", cursor, err)
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: "quest-crystal", Quantity: assets.StackLimit}
	if err := bag.CreditReward(ctx, player.ID, "test", "fill", nil, full); err != nil {
		t.Fatal(err)
	}
	complete(objective, true, abort)
	wallet, err := assets.ReadWallet(ctx, store.DB(), player.ID)
	if err != nil || wallet["silver"] != 0 {
		t.Fatalf("partial quest settlement left currency: %+v (%v)", wallet, err)
	}
	if mail, err := assets.ReadMail(ctx, store.DB(), player.ID, 0); err != nil || len(mail) != 0 {
		t.Fatalf("aborted quest settlement left mail: %+v (%v)", mail, err)
	}
	var companions int
	const countCompanions = `SELECT count(*) FROM characters WHERE account_id=$1 AND template_key='quest-companion'`
	if err := store.DB().QueryRowContext(ctx, countCompanions, player.AccountID).Scan(&companions); err != nil || companions != 0 {
		t.Fatalf("aborted quest settlement left %d companion characters (%v)", companions, err)
	}
	first := complete(objective, false, nil)
	second := complete(objective, false, nil)
	if first.Status != "completed" || first.RewardReceipt == nil || second.RewardReceipt == nil ||
		!first.RewardReceipt.GrantedAt.Equal(second.RewardReceipt.GrantedAt) ||
		len(first.RewardReceipt.Items) != 0 || len(first.RewardReceipt.Currencies) != 0 ||
		!reflect.DeepEqual(first.RewardReceipt.Mail, second.RewardReceipt.Mail) || len(first.RewardReceipt.Mail) != 2 ||
		first.RewardReceipt.Mail[0].ExpiresAt == nil || len(first.RewardReceipt.Mail[0].Attachments) != 2 ||
		first.RewardReceipt.Mail[0].Attachments[1].Key != full.Key || first.RewardReceipt.Mail[1].ExpiresAt != nil ||
		len(first.RewardReceipt.Mail[1].Attachments) != 1 || first.RewardReceipt.Mail[1].Attachments[0].Quantity != 7 {
		t.Fatalf("completion and retry returned different or missing rewards: %+v, %+v", first, second)
	}
	if given, replay := first.RewardReceipt.Character, second.RewardReceipt.Character; given == nil || replay == nil ||
		*given != *replay || !given.Created || given.CopiesReceived != 1 || given.CharacterID == "" {
		t.Fatalf("quest reward did not create and replay one companion: %+v / %+v", given, replay)
	}
	if err := store.DB().QueryRowContext(ctx, countCompanions, player.AccountID).Scan(&companions); err != nil || companions != 1 {
		t.Fatalf("replaying quest reward left %d companion characters (%v)", companions, err)
	}
	given := first.RewardReceipt.Character
	if view, err := s.characterGrowth(ctx, player.AccountID, given.CharacterID); err != nil || view.Level != 1 || view.Template != quest.Reward.CharacterTemplate {
		t.Fatalf("wrong quest companion growth: %+v (%v)", view, err)
	}
	var pages, crystals int64
	if err := store.DB().QueryRowContext(ctx, `SELECT
		COALESCE((SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key='quest-page'),0),
		(SELECT quantity FROM item_stacks WHERE character_id=$1 AND item_key='quest-crystal')`, player.ID).
		Scan(&pages, &crystals); err != nil || pages != 0 || crystals != assets.StackLimit {
		t.Fatalf("loot was applied incorrectly: %d pages, %d crystals (%v)", pages, crystals, err)
	}
	if wallet, err := assets.ReadWallet(ctx, store.DB(), player.ID); err != nil || wallet["silver"] != 0 {
		t.Fatalf("mailed currency also appeared in the wallet: %+v (%v)", wallet, err)
	}
	var notifications int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM notifications WHERE account_id=$1`,
		user.ID).Scan(&notifications); err != nil || notifications != 0 {
		t.Fatalf("quest completion created inbox entries: %d (%v)", notifications, err)
	}
	archive, err := store.ExportAccount(ctx, user.ID, ExportAccountData)
	var data accountGameExport
	if err != nil || json.Unmarshal(archive.GameData, &data) != nil || data.PlayerSave == nil ||
		!slices.ContainsFunc(data.PlayerSave.Quests, func(cursor quests.Cursor) bool {
			return cursor.Key == quest.Key && cursor.RewardReceipt != nil && cursor.RewardReceipt.GrantedAt.Equal(first.RewardReceipt.GrantedAt)
		}) {
		t.Fatalf("archive lost the saved reward receipt: %v", err)
	}
}
