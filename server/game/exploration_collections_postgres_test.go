package game

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/objectives"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/persistence/postgres"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
	"github.com/kiroeko/astra-wanderer/server/platform/services/worlds"
)

func TestPostgresWorldCollectionClaimsHaveOneOwnerAndGeneration(t *testing.T) {
	store := testStore(t)
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	layouts, err := exploration.Load("")
	if err != nil {
		t.Fatal(err)
	}
	layout := &layouts[0]
	service := Service{Store: store, layouts: map[string]*exploration.Layout{layout.Key: layout}}
	newCharacter := func(name string) backend.Character {
		t.Helper()
		account, err := store.CreateAccount(ctx, identity.PasswordRegistration{Username: strings.ToLower(rand.Text()), DisplayName: name, Password: rand.Text()}, backend.Player)
		if err != nil {
			t.Fatal(err)
		}
		character, err := store.CreateCharacter(ctx, account.ID, name, "vanguard", []byte(`{"level":1}`))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
			return struct{}{}, assets.BindBackpackTx(ctx, tx, account.ID, character.ID)
		}); err != nil {
			t.Fatal(err)
		}
		return character
	}
	owner, visitor := newCharacter("Collector"), newCharacter("Guest")
	alternate, err := store.CreateCharacter(ctx, owner.AccountID, "Alternate", "vanguard", []byte(`{"level":1}`))
	if err != nil {
		t.Fatal(err)
	}
	newPlace := func(character backend.Character) lootLocation {
		t.Helper()
		world := rand.Text()
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO world_states
			(id,owner_id,mode_key,format_version,state_data,personal) VALUES ($1,$2,$3,1,'{}'::jsonb,true)`,
			world, character.AccountID, layout.Key); err != nil {
			t.Fatal(err)
		}
		return lootLocation{worldID: world, mapKey: layout.Key}
	}
	firstWorld, secondWorld := newPlace(owner), newPlace(visitor)
	chest, _ := layout.CollectionNode("camp-supply")
	mint, _ := layout.CollectionNode("camp-mint")
	claim := func(place lootLocation, character backend.Character, node exploration.CollectionNode, gen int64, closeEnough bool) (exploration.CollectionReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (exploration.CollectionReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, character.AccountID, character.ID)
			if err != nil {
				return exploration.CollectionReceipt{}, err
			}
			return service.claimCollectionTx(ctx, tx, place, profile.Profile, node, gen, closeEnough, nil)
		})
	}
	if _, err := claim(firstWorld, owner, chest, 1, false); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("out-of-range chest claim: %v", err)
	}
	if _, err := claim(firstWorld, owner, chest, 2, true); !errors.Is(err, exploration.ErrCollectionUnavailable) {
		t.Fatalf("forged initial generation: %v", err)
	}
	if _, err := claim(firstWorld, visitor, chest, 1, true); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a visitor claimed an unopened host chest: %v", err)
	}
	service.templates, err = roles.NewTemplateCatalog([]roles.TemplateSpec{{Key: "vanguard", Name: "Vanguard", Initial: []byte(`{"level":1}`)}})
	if err != nil {
		t.Fatal(err)
	}
	chest.RequiresExplorationSkill = "survey"
	if _, err := claim(firstWorld, owner, chest, 1, true); !errors.Is(err, exploration.ErrCollectionSkill) {
		t.Fatalf("claim without the skill: %v", err)
	}
	incorrect := firstWorld
	incorrect.member.Actor = combat.WithView(netcode.ActorState{}, &combat.View{CharacterTemplate: "vanguard", Health: 0})
	if _, err := claim(incorrect, owner, chest, 1, true); !errors.Is(err, exploration.ErrCollectionSkill) {
		t.Fatalf("defeated character used an exploration skill: %v", err)
	}
	firstWorld.member.Actor = combat.WithView(firstWorld.member.Actor, &combat.View{CharacterTemplate: "vanguard", Health: 100})
	secondWorld.member.Actor = firstWorld.member.Actor
	type outcome struct {
		receipt exploration.CollectionReceipt
		err     error
	}
	results := make(chan outcome, 2)
	for range 2 {
		go func() {
			receipt, err := claim(firstWorld, owner, chest, 1, true)
			results <- outcome{receipt, err}
		}()
	}
	one, two := <-results, <-results
	if one.err != nil || two.err != nil || !reflect.DeepEqual(one.receipt, two.receipt) || one.receipt.ID == "" ||
		one.receipt.Progress.Experience != 0 || one.receipt.AvailableAt != nil {
		t.Fatalf("concurrent first chest claims: %+v, %+v", one, two)
	}
	claimOK := func(place lootLocation, character backend.Character, node exploration.CollectionNode, gen int64, inRange bool) exploration.CollectionReceipt {
		t.Helper()
		receipt, err := claim(place, character, node, gen, inRange)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	if later := claimOK(incorrect, owner, chest, 1, false); !reflect.DeepEqual(later, one.receipt) {
		t.Fatalf("claim did not replay its receipt: %+v", later)
	}
	if _, err := claim(firstWorld, owner, chest, 2, true); !errors.Is(err, exploration.ErrCollectionUnavailable) {
		t.Fatalf("claimed chest renewed: %v", err)
	}
	if _, err := claim(firstWorld, alternate, chest, 1, true); !errors.Is(err, exploration.ErrCollectionUnavailable) {
		t.Fatalf("switching characters reset a chest claim: %v", err)
	}
	if receipt := claimOK(secondWorld, visitor, chest, 1, true); receipt.ID == one.receipt.ID {
		t.Fatal("independent worlds returned the same chest receipt")
	}
	stock, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	full := assets.ItemStack{Key: mint.Reward.Item, Quantity: assets.StackLimit}
	if err := stock.CreditReward(ctx, owner.ID, "fixture", "fill-gather", nil, full); err != nil {
		t.Fatal(err)
	}
	if _, err := claim(firstWorld, owner, mint, 1, true); !errors.Is(err, assets.ErrInventoryLimit) {
		t.Fatalf("full backpack consumed a gathering opportunity: %v", err)
	}
	if view, err := service.nearbyCollections(ctx, firstWorld, owner.Profile); err != nil || len(view) != 1 || !view[0].Ready || view[0].Generation != 1 {
		t.Fatalf("full backpack advanced gathering state: %+v (%v)", view, err)
	}
	if spent, err := stock.Spend(ctx, owner.ID, "fixture", "clear-gather", nil, full); err != nil || !spent {
		t.Fatalf("could not free gathering space: %t (%v)", spent, err)
	}
	type gathering struct {
		character backend.Character
		outcome
	}
	gatherings := make(chan gathering, 2)
	for _, character := range []backend.Character{owner, visitor} {
		go func() {
			receipt, err := claim(firstWorld, character, mint, 1, true)
			gatherings <- gathering{character, outcome{receipt, err}}
		}()
	}
	winner, other := <-gatherings, <-gatherings
	if winner.err != nil {
		winner, other = other, winner
	}
	if winner.err != nil || !errors.Is(other.err, exploration.ErrCollectionUnavailable) {
		t.Fatalf("gathering must have exactly one winner: %v and %v", winner.err, other.err)
	}
	minted := winner.receipt
	if minted.AvailableAt == nil || !minted.AvailableAt.After(time.Now().UTC()) {
		t.Fatalf("missing persistent gathering cooldown: %+v", minted)
	}
	if replay := claimOK(firstWorld, winner.character, mint, 1, false); !reflect.DeepEqual(replay, minted) {
		t.Fatalf("gathering retry changed the original award: %+v", replay)
	}
	goals, err := (PlayerStart{}).WithObjectives([]objectives.Definition{{Key: "chests", Name: "Chests", Kind: objectives.Achievement,
		Event: objectives.Chest, Target: 5, Reward: []assets.ItemStack{{Key: "token", Quantity: 1}}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, character := range []backend.Character{owner, visitor} {
		views, err := goals.objectives.Views(ctx, store.DB(), character.AccountID, true, service.readObjectiveState)
		if err != nil || len(views) != 1 || views[0].Count != 1 {
			t.Fatalf("only the fresh chest should count toward chest achievements: %+v (%v)", views, err)
		}
	}
	if _, err := claim(firstWorld, owner, mint, 2, true); !errors.Is(err, exploration.ErrCollectionUnavailable) {
		t.Fatalf("gathering before cooldown: %v", err)
	}
	for _, character := range []backend.Character{owner, visitor, alternate} {
		view, err := service.nearbyCollections(ctx, firstWorld, character.Profile)
		if err != nil || len(view) != 1 || view[0].Key != mint.Key || view[0].Ready || view[0].Generation != 2 ||
			view[0].AvailableAt == nil || !view[0].AvailableAt.Equal(*minted.AvailableAt) {
			t.Fatalf("characters did not see the same gathering cooldown: %v, %v", view, err)
		}
	}
	remote := firstWorld
	remote.member.Actor = netcode.ActorState{X: 20_000, Z: 10_000}
	if far, err := service.nearbyCollections(ctx, remote, owner.Profile); err != nil || len(far) != 0 {
		t.Fatalf("distant node projection: %v, %v", far, err)
	}
	independent := claimOK(secondWorld, visitor, mint, 1, true)
	if independent.ID == minted.ID {
		t.Fatal("a shared gathering cooldown leaked into a separate world")
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_collection_states SET
		available_at=statement_timestamp()-interval '1 second' WHERE world_id=$1 AND map_key=$2 AND node_key=$3`,
		firstWorld.worldID, firstWorld.mapKey, mint.Key); err != nil {
		t.Fatal(err)
	}
	rolledBack := errors.New("after granting the collection")
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (struct{}, error) {
		profile, err := backend.LockCharacterInTx(ctx, tx, winner.character.AccountID, winner.character.ID)
		if err != nil {
			return struct{}{}, err
		}
		if _, err := service.claimCollectionTx(ctx, tx, firstWorld, profile.Profile, mint, 2, true, nil); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, rolledBack
	}); !errors.Is(err, rolledBack) {
		t.Fatalf("unable to exercise the rollback: %v", err)
	}
	if renewable := claimOK(firstWorld, other.character, mint, 2, true); renewable.ID == minted.ID || renewable.Generation != 2 {
		t.Fatalf("fresh gathering generation reused old identity: %+v", renewable)
	}
	bag, err := store.Inventory(ctx, owner.AccountID, owner.ID)
	var ledger, receipts int
	if err := store.DB().QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM asset_ledger WHERE character_id IN ($1,$2) AND source='collection'),
		(SELECT count(*) FROM exploration_collection_receipts WHERE world_id IN ($3,$4))`,
		owner.ID, visitor.ID, firstWorld.worldID, secondWorld.worldID).Scan(&ledger, &receipts); err != nil {
		t.Fatal(err)
	}
	if err != nil || ledger != 5 || receipts != 5 ||
		!reflect.DeepEqual(bag.Items, []backend.ItemStack{{Key: "forest-mint", Quantity: 1}, {Key: "forest-supply", Quantity: 1}}) {
		t.Fatalf("the replay or failed transaction affected inventory, ledger or receipts: %+v, ledger %d, receipts %d, %v", bag, ledger, receipts, err)
	}

	cache, ok := layout.CollectionNode("ruins-cache")
	if !ok || cache.RequiresMechanism == "" {
		t.Fatal("the forest layout is missing its gated chest")
	}
	firstWorld.member.Actor = netcode.ActorState{X: -9_400, Z: 3_400}
	secondWorld.member.Actor = firstWorld.member.Actor
	cacheView := func(place lootLocation, character backend.Character) exploration.CollectionNodeView {
		t.Helper()
		views, err := service.nearbyCollections(ctx, place, character.Profile)
		if err != nil {
			t.Fatal(err)
		}
		for _, view := range views {
			if view.Key == cache.Key {
				return view
			}
		}
		t.Fatal("missing nearby ruins cache")
		return exploration.CollectionNodeView{}
	}
	claimCache := func(place lootLocation, character backend.Character, reachable bool) (exploration.CollectionReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (exploration.CollectionReceipt, error) {
			active, err := exploration.ReadOpenMechanisms(ctx, tx, place.worldID, layout.Key)
			if err != nil {
				return exploration.CollectionReceipt{}, err
			}
			profile, err := backend.LockCharacterInTx(ctx, tx, character.AccountID, character.ID)
			if err != nil {
				return exploration.CollectionReceipt{}, err
			}
			return service.claimCollectionTx(ctx, tx, place, profile.Profile, cache, 1, reachable, active)
		})
	}
	if view := cacheView(firstWorld, owner); !view.Locked || view.Ready {
		t.Fatalf("the closed shared prerequisite permits a personal claim: %+v", view)
	}
	if _, err := claimCache(firstWorld, owner, true); !errors.Is(err, exploration.ErrCollectionLocked) {
		t.Fatalf("claim ignored the closed shared prerequisite: %v", err)
	}
	if _, err := postgres.InTx(ctx, store.DB(), func(tx *sql.Tx) (worlds.Snapshot, error) {
		saved, err := worlds.LockPersonalTx(ctx, tx, firstWorld.worldID)
		if err != nil {
			return worlds.Snapshot{}, err
		}
		if _, _, err := exploration.RecordMechanismTx(ctx, tx, saved, layout.Key, cache.RequiresMechanism); err != nil {
			return worlds.Snapshot{}, err
		}
		return worlds.SaveTx(ctx, tx, saved, saved.Data)
	}); err != nil {
		t.Fatal(err)
	}
	if view := cacheView(firstWorld, owner); view.Locked || !view.Ready {
		t.Fatalf("the committed mechanism did not unlock the visible cache: %+v", view)
	}
	if view := cacheView(secondWorld, visitor); !view.Locked || view.Ready {
		t.Fatalf("shared unlock escaped its host's world: %+v", view)
	}
	if _, err := claimCache(firstWorld, owner, false); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("unlock bypassed authoritative reachability: %v", err)
	}
	if _, err := claimCache(firstWorld, visitor, true); !errors.Is(err, identity.ErrForbidden) {
		t.Fatalf("a shared door unlock allowed a visitor to take the chest: %v", err)
	}
	oneCache, err := claimCache(firstWorld, owner, true)
	if err != nil || oneCache.Item.Key != "ruins-token" {
		t.Fatalf("owner could not collect the guarded chest: %+v, %v", oneCache, err)
	}
	views, err := service.nearbyCollections(ctx, firstWorld, visitor.Profile)
	for _, view := range views {
		if view.Key == cache.Key {
			t.Fatal("the claimed cache still appeared in the visitor's view")
		}
	}
	if err != nil {
		t.Fatal(err)
	}
}
