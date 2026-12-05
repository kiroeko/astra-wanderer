package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/profile"
	"github.com/kiroeko/astra-wanderer/server/game/quests"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/core/outbox"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresCharacterAffinityUsesKillRosterAndSurvivesArchive(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	_, guest, _ := progressionFixture(t, store)
	ctx := t.Context()
	partner, err := store.CreateCharacter(ctx, owner.AccountID, "Partner", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	specs := s.templates.Definitions()
	specs[0].AffinityUnlocks = []roles.AffinityUnlock{
		{Level: 2, Kind: "text", Key: "letter", Content: "Letter to the pathfinder"},
		{Level: 2, Kind: "title", Key: "companion"},
		{Level: 2, Kind: "quest", Key: "private-test"},
	}
	s.templates, err = roles.NewTemplateCatalog(specs)
	if err != nil {
		t.Fatal(err)
	}
	start := PlayerStart{mode: save.WorldMode, quests: s.quests, worldPolicies: s.worldPolicies, profiles: s.profiles}
	start, err = start.WithAffinityUnlocks(s.templates)
	if err != nil {
		t.Fatal(err)
	}
	s.profiles = start.profiles
	quest, _ := s.quests.Find("private-test")
	if err := s.requireQuestUnlock(ctx, store.DB(), owner.AccountID, quest); err != quests.ErrLocked {
		t.Fatalf("quest was not locked by affinity: %v", err)
	}
	check := func(account, id string, want int64) {
		t.Helper()
		view, err := s.characterGrowth(ctx, account, id)
		if err != nil || view.Affinity.Experience != want || view.Level != 1 || view.Experience != 0 {
			t.Fatalf("wrong affinity and character growth: %+v (%v), want affinity %d", view, err, want)
		}
	}
	layout := *s.layouts[save.WorldMode]
	layout.GuardAffinityExperience = map[string]int64{layout.GuardSpawnKeys[0]: 250, layout.GuardSpawnKeys[1]: 0}
	if err := layout.Validate(); err != nil {
		t.Fatal(err)
	}
	const defeated = 20
	commit := GuardDropCommitter(func(ctx context.Context, message outbox.Message) error {
		return s.PersistGuardDrops(ctx, message)
	}, defeated, &layout)
	at := time.Now().UTC().Truncate(time.Microsecond)
	kill := func(tick netcode.Tick, guard netcode.ActorID) {
		t.Helper()
		event := exploration.GuardDefeatEvent(netcode.WorldEvent{Kind: defeated, Target: guard},
			exploration.Point{}, 1, []netcode.ActorID{1}, 1)
		exploration.CaptureGuardRosters(&event, func(seat netcode.ActorID) ([]string, bool) {
			return []string{owner.ID, partner.ID, "trial.character"}, seat == 1
		})
		batch := netcode.RoomEvents{Room: "affinity-test", Epoch: 1, Tick: tick, OccurredAt: at, Events: []netcode.WorldEvent{event},
			Members: []netcode.RoomMember{{Actor: 1, Principal: owner.ID, State: netcode.MemberConnected}, {Actor: 2, Principal: guest.ID, State: netcode.MemberConnected}}}
		if err := commit(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	check(owner.AccountID, owner.ID, 0)
	// The saved formation only includes the protagonist. The kill must use
	// the roster captured in the room, even when delivery is retried later.
	kill(1, combat.FirstGuardActor+1)
	check(owner.AccountID, owner.ID, 0)
	kill(2, combat.FirstGuardActor)
	kill(2, combat.FirstGuardActor)
	check(owner.AccountID, owner.ID, 250)
	check(owner.AccountID, partner.ID, 250)
	check(guest.AccountID, guest.ID, 0)
	if err := s.requireQuestUnlock(ctx, store.DB(), owner.AccountID, quest); err != nil {
		t.Fatalf("quest remained locked after the affinity milestone: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		presentation, err := profile.ExportTx(ctx, tx, owner.AccountID)
		if err == nil && !slices.Contains(presentation.Unlocked["title"], "companion") {
			t.Fatal("affinity cosmetic was not unlocked")
		}
		return struct{}{}, err
	}); err != nil {
		t.Fatal(err)
	}
	for tick := netcode.Tick(3); tick <= 8; tick++ {
		kill(tick, combat.FirstGuardActor)
	}
	check(owner.AccountID, owner.ID, 1050)
	check(owner.AccountID, partner.ID, 1050)
	archive, err := store.ExportAccount(ctx, owner.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{owner.ID, partner.ID}
	plan, err := start.PrepareAccountImportData(archive.GameData, ids)
	if err != nil || plan.Apply == nil {
		t.Fatalf("cannot import affinity archive: %v", err)
	}
	newAccount, err := store.CreateAccount(ctx, identity.PasswordRegistration{
		Username: strings.ToLower(rand.Text()), Password: rand.Text(), DisplayName: "Archive owner",
	}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	mapping := make(map[string]string, 2)
	for _, id := range ids {
		before, err := store.Character(ctx, owner.AccountID, id)
		if err != nil {
			t.Fatal(err)
		}
		created, err := store.CreateCharacter(ctx, newAccount.ID, before.Name, before.Template, before.Save.Data)
		if err != nil {
			t.Fatal(err)
		}
		mapping[id] = created.ID
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		return struct{}{}, plan.Apply(ctx, tx, newAccount.ID, mapping)
	}); err != nil {
		t.Fatal(err)
	}
	check(newAccount.ID, mapping[owner.ID], 1050)
	check(newAccount.ID, mapping[partner.ID], 1050)
}
