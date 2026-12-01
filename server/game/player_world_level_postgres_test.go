package game

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresWorldLevelUnlockAndAdjustment(t *testing.T) {
	store := testStore(t)
	s, profile, save := progressionFixture(t, store)
	ctx, account := t.Context(), profile.AccountID
	finishFixtureTutorial(t, store, account)
	rules := PlayerProgressRules{ExperienceThresholds: []int64{0, 10, 20, 30}, WorldUnlockLevels: []int{1, 2, 3, 4}}
	start, err := (PlayerStart{}).WithProgression(&rules)
	if err != nil {
		t.Fatal(err)
	}
	s.progression = start.progression
	rules.ExperienceThresholds[1] = 100 // The live release owns its thresholds.

	commit := func(work func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, work(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	read := func(experience int64, player, active, unlocked int) WorldProgress {
		t.Helper()
		view, err := s.playerSaveView(ctx, account)
		if err != nil || view.PlayerExperience != experience || view.PlayerLevel != player ||
			view.WorldLevel != active || view.UnlockedWorldLevel != unlocked {
			t.Fatalf("incorrect account or world level: %+v %v", view.WorldProgress, err)
		}
		return view.WorldProgress
	}
	assertWorldStartRank := func(revision uint64, level uint32) {
		t.Helper()
		scaling := exploration.DefaultEncounterScaling()
		layout := exploration.Layout{EncounterScaling: &scaling}
		commit(func(tx *sql.Tx) error {
			data, err := LoadExpeditionRoomStart(ctx, tx, save.WorldID, &layout, 60, false)
			if err != nil {
				return err
			}
			rank, cooldowns, err := layout.DecodeRoomStart(data, 60)
			if err != nil || rank.Revision != revision || rank.Level != level || len(cooldowns) != 0 {
				t.Fatalf("fresh world start got rank %+v, want revision %d and level %d (%v)", rank, revision, level, err)
			}
			return nil
		})
	}
	change := func(level int, expected error) WorldProgress {
		t.Helper()
		progression, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (WorldProgress, error) {
			return s.changeWorldLevelTx(ctx, tx, account, level)
		})
		if !errors.Is(err, expected) {
			t.Fatalf("world level %d returned %v, expected %v", level, err, expected)
		}
		return progression
	}
	expire := func() {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, `UPDATE player_saves SET world_change_after=clock_timestamp()-interval '1 second'
			WHERE account_id=$1`, account); err != nil {
			t.Fatal(err)
		}
	}

	read(0, 1, 1, 1)
	assertWorldStartRank(1, 1)
	material := exploration.CollectionNode{Key: "rank-supply", Kind: exploration.CollectionChest, PlayerXP: 9,
		Reward: exploration.Drop{Item: "rank-material", Quantity: 1}}
	for range 2 {
		commit(func(tx *sql.Tx) error {
			receipt, err := s.claimCollectionTx(ctx, tx, lootLocation{worldID: save.WorldID, mapKey: save.WorldMode}, profile, material, 1, true, nil)
			if err == nil && receipt.Progress.Experience != 0 {
				t.Fatal("player experience affected character experience")
			}
			return err
		})
	}
	read(9, 1, 1, 1)
	story, _ := s.quests.find("npc-test")
	story.PlayerXP = 11
	member := RoomObservation{WorldID: save.WorldID, Mode: save.WorldMode, Owner: account, Personal: true, HasActor: true,
		Actor: combat.WithView(netcode.ActorState{X: save.Position.X, Z: save.Position.Z}, &combat.View{Health: 100})}
	for _, op := range []struct {
		step   string
		action questAction
	}{{"", enterQuest}, {"first", startQuestDialogue}, {"first", completeQuestStep},
		{"second", startQuestDialogue}, {"second", completeQuestStep}, {"second", completeQuestStep}} {
		commit(func(tx *sql.Tx) error {
			_, _, err := s.changeRoomQuestTx(ctx, tx, account, op.step, op.action, member, story, "npc-start")
			return err
		})
	}
	auto := read(20, 3, 3, 3)
	assertWorldStartRank(2, 3)
	if auto.WorldChangeAfter == nil {
		t.Fatal("the automatic upgrade did not start a cooldown")
	}
	change(4, errWorldLevelLocked)
	change(2, errWorldLevelCooldown)
	expire()
	s.HasWorldGuests = func(_ context.Context, _ *sql.Tx, world, owner string) (bool, error) {
		if world != save.WorldID || owner != account {
			t.Fatalf("world occupancy queried the wrong campaign: %q %q", world, owner)
		}
		return true, nil
	}
	change(2, errWorldLevelVisitors)
	s.HasWorldGuests = directory.HasWorldGuestsTx
	lower := change(2, nil)
	retry := change(2, nil)
	assertWorldStartRank(3, 2)
	if lower.WorldChangeAfter == nil || lower.PlayerLevel != 3 || lower.UnlockedWorldLevel != 3 ||
		retry.WorldChangeAfter == nil || !lower.WorldChangeAfter.Equal(*retry.WorldChangeAfter) {
		t.Fatalf("lowering the world changed the player level, unlock or repeated-write cooldown: %+v", lower)
	}
	change(3, errWorldLevelCooldown)
	commit(func(tx *sql.Tx) error { return s.awardPlayerExperience(ctx, tx, account, 9) })
	read(29, 3, 2, 3)
	commit(func(tx *sql.Tx) error { return s.awardPlayerExperience(ctx, tx, account, 1) })
	newRank := read(30, 4, 4, 4)
	assertWorldStartRank(4, 4)
	if newRank.WorldChangeAfter == nil || newRank.WorldChangeAfter.Before(*lower.WorldChangeAfter) {
		t.Fatalf("unlocking a new world level did not refresh the cooldown: %+v", newRank)
	}
	change(3, errWorldLevelCooldown)
	expire()
	change(3, nil)
	var seconds float64
	if err := store.DB().QueryRowContext(ctx, `SELECT EXTRACT(EPOCH FROM (world_change_after-clock_timestamp()))
		FROM player_saves WHERE account_id=$1`, account).Scan(&seconds); err != nil || seconds < (24*time.Hour-time.Minute).Seconds() ||
		seconds > (24*time.Hour).Seconds() {
		t.Fatalf("world level cooldown is not one day: %g seconds, %v", seconds, err)
	}
}
