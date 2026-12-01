package game

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/rooms/directory"
)

func TestPostgresCharacterBondsUseAuthorityCheckpointsAndSurviveArchive(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	second, err := store.CreateCharacter(ctx, owner.AccountID, "Partner", owner.Template, owner.Save.Data)
	if err != nil {
		t.Fatal(err)
	}
	team, err := readFormation(ctx, store.DB(), owner.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	team.Characters = append(team.Characters, second.ID)
	transact := func(apply func(*sql.Tx) error) {
		t.Helper()
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) { return struct{}{}, apply(tx) }); err != nil {
			t.Fatal(err)
		}
	}
	transact(func(tx *sql.Tx) error {
		_, err := writeFormation(ctx, tx, owner.AccountID, team)
		return err
	})
	room := directory.RoomView{ID: "forest-room", CreateRoom: directory.CreateRoom{Mode: save.WorldMode, Personal: true},
		Owner: owner.AccountID, WorldID: save.WorldID}
	checkpoint := func(room directory.RoomView, active string, rate uint32, since netcode.Tick, ticks map[string]uint64) {
		t.Helper()
		data, err := json.Marshal(combat.FormationProgress{ID: team.ID, Active: active, Slots: team.Characters,
			Health: map[string]int32{owner.ID: 170, second.ID: 150}, Control: &combat.FormationControl{Since: since, Rate: rate, Ticks: ticks}})
		if err != nil {
			t.Fatal(err)
		}
		actor := combat.WithView(netcode.ActorState{ID: 1 << 30, ControlledBy: 1, X: save.Position.X, Z: save.Position.Z, SeatData: data},
			&combat.View{CharacterId: active, Health: 170, MaxHealth: 200})
		transact(func(tx *sql.Tx) error { return s.SavePlayerActor(ctx, tx, room, owner, actor, false) })
	}
	check := func(account, character string, seconds, points int64) {
		t.Helper()
		view, err := s.characterGrowth(ctx, account, character, "")
		if err != nil || view.ControlledSeconds != seconds || view.Favor != points || view.Experience != 0 {
			t.Fatalf("wrong favor or experience for %s: %+v (%v)", character, view, err)
		}
	}
	for range 2 {
		checkpoint(room, owner.ID, 60, 10, map[string]uint64{owner.ID: 3_600})
	}
	check(owner.AccountID, owner.ID, 60, 1)
	check(owner.AccountID, second.ID, 0, 0)
	checkpoint(room, second.ID, 60, 10, map[string]uint64{owner.ID: 3_600, second.ID: 1_800})
	checkpoint(room, second.ID, 60, 10, map[string]uint64{owner.ID: 3_500, second.ID: 1_700})
	check(owner.AccountID, owner.ID, 60, 1)
	check(owner.AccountID, second.ID, 30, 0)
	checkpoint(room, second.ID, 60, 10, map[string]uint64{owner.ID: 3_600, second.ID: 3_060})
	other := room
	other.ID = "reopened-forest"
	checkpoint(other, second.ID, 30, 1, map[string]uint64{second.ID: 270})
	check(owner.AccountID, second.ID, 60, 1)
	archive, err := store.ExportAccount(ctx, owner.AccountID, ExportAccountData)
	if err != nil {
		t.Fatal(err)
	}
	start := PlayerStart{mode: save.WorldMode, quests: s.quests, worldPolicies: s.worldPolicies}
	plan, err := start.PrepareAccountImportData(archive.GameData, team.Characters)
	if err != nil || plan.Apply == nil {
		t.Fatalf("cannot restore an exported bond: %v", err)
	}
	newAccount, err := store.CreateAccount(ctx, identity.PasswordRegistration{
		Username: strings.ToLower(rand.Text()), Password: rand.Text(), DisplayName: "Archive owner",
	}, backend.Player)
	if err != nil {
		t.Fatal(err)
	}
	mapping := make(map[string]string, 2)
	for _, id := range team.Characters {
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
	transact(func(tx *sql.Tx) error { return plan.Apply(ctx, tx, newAccount.ID, mapping) })
	check(newAccount.ID, mapping[owner.ID], 60, 1)
	check(newAccount.ID, mapping[second.ID], 60, 1)
}
