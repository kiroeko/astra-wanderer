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

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/backend"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/identity"
)

func TestPostgresPrivateCollectionClaimsFollowTheAccountAndWorld(t *testing.T) {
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
	claim := func(place lootLocation, character backend.Character, node exploration.CollectionNode, gen int64, closeEnough bool) (CollectionReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (CollectionReceipt, error) {
			profile, err := backend.LockCharacterInTx(ctx, tx, character.AccountID, character.ID)
			if err != nil {
				return CollectionReceipt{}, err
			}
			return claimCollectionTx(ctx, tx, place, profile.Profile, node, gen, closeEnough, nil)
		})
	}
	if _, err := claim(firstWorld, owner, chest, 1, false); !errors.Is(err, errInteractionOutOfRange) {
		t.Fatalf("out-of-range chest claim: %v", err)
	}
	if _, err := claim(firstWorld, owner, chest, 2, true); !errors.Is(err, errCollectionUnavailable) {
		t.Fatalf("forged initial generation: %v", err)
	}
	type outcome struct {
		receipt CollectionReceipt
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
		one.receipt.Progress.Experience != chest.Reward.Experience || one.receipt.AvailableAt != nil {
		t.Fatalf("concurrent first chest claims: %+v, %+v", one, two)
	}
	claimOK := func(place lootLocation, character backend.Character, node exploration.CollectionNode, gen int64, inRange bool) CollectionReceipt {
		t.Helper()
		receipt, err := claim(place, character, node, gen, inRange)
		if err != nil {
			t.Fatal(err)
		}
		return receipt
	}
	if later := claimOK(firstWorld, owner, chest, 1, false); !reflect.DeepEqual(later, one.receipt) {
		t.Fatalf("claim did not replay its receipt: %+v", later)
	}
	if _, err := claim(firstWorld, owner, chest, 2, true); !errors.Is(err, errCollectionUnavailable) {
		t.Fatalf("claimed chest renewed: %v", err)
	}
	if _, err := claim(firstWorld, alternate, chest, 1, true); !errors.Is(err, errCollectionUnavailable) {
		t.Fatalf("switching characters reset a chest claim: %v", err)
	}
	for _, receipt := range []CollectionReceipt{claimOK(firstWorld, visitor, chest, 1, true), claimOK(secondWorld, owner, chest, 1, true)} {
		if receipt.ID == one.receipt.ID {
			t.Fatal("private chest claim escaped its character or world")
		}
	}
	minted := claimOK(firstWorld, owner, mint, 1, true)
	if minted.AvailableAt == nil || !minted.AvailableAt.After(time.Now().UTC()) {
		t.Fatalf("missing persistent gathering cooldown: %+v", minted)
	}
	if _, err := claim(firstWorld, owner, mint, 2, true); !errors.Is(err, errCollectionUnavailable) {
		t.Fatalf("gathering before cooldown: %v", err)
	}
	view, err := service.nearbyCollections(ctx, firstWorld, owner.Profile)
	if err != nil || len(view) != 1 || view[0].Key != mint.Key || view[0].Ready || view[0].Generation != 2 {
		t.Fatalf("owner collection projection: %v, %v", view, err)
	}
	if alt, err := service.nearbyCollections(ctx, firstWorld, alternate.Profile); err != nil || len(alt) != 1 || alt[0].Key != mint.Key || !alt[0].Ready {
		t.Fatalf("alternate character refreshed a chest or inherited a resource cooldown: %v, %v", alt, err)
	}
	remote := firstWorld
	remote.member.Actor = netcode.ActorState{X: 20_000, Z: 10_000}
	if far, err := service.nearbyCollections(ctx, remote, owner.Profile); err != nil || len(far) != 0 {
		t.Fatalf("distant node projection: %v, %v", far, err)
	}
	if visitorView, err := service.nearbyCollections(ctx, firstWorld, visitor.Profile); err != nil || len(visitorView) != 1 || !visitorView[0].Ready {
		t.Fatalf("visitor's gathering state reused the owner's cooldown: %v, %v", visitorView, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE exploration_collection_receipts SET
		claimed_at = statement_timestamp()-interval '2 second', available_at = statement_timestamp()-interval '1 second' WHERE id=$1`, minted.ID); err != nil {
		t.Fatal(err)
	}
	if renewable := claimOK(firstWorld, owner, mint, 2, true); renewable.ID == minted.ID || renewable.Generation != 2 {
		t.Fatalf("fresh gathering generation reused old identity: %+v", renewable)
	}
	bag, err := store.Inventory(ctx, owner.AccountID, owner.ID)
	var ledger int
	if ledgerErr := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM asset_ledger WHERE character_id=$1 AND source='collection'`, owner.ID).
		Scan(&ledger); ledgerErr != nil {
		t.Fatal(ledgerErr)
	}
	if err != nil || ledger != 4 || !reflect.DeepEqual(bag.Items, []backend.ItemStack{{Key: "forest-mint", Quantity: 2}, {Key: "forest-supply", Quantity: 2}}) {
		t.Fatalf("replayed grants touched inventories or ledger: %+v, ledger %d, %v", bag, ledger, err)
	}

	cache, ok := layout.CollectionNode("ruins-cache")
	if !ok || cache.RequiresMechanism == "" {
		t.Fatal("the forest layout is missing its gated chest")
	}
	firstWorld.member.Actor = netcode.ActorState{X: -9_400, Z: 3_400}
	secondWorld.member.Actor = firstWorld.member.Actor
	cacheView := func(place lootLocation, character backend.Character) CollectionNodeView {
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
		return CollectionNodeView{}
	}
	claimCache := func(place lootLocation, character backend.Character, reachable bool) (CollectionReceipt, error) {
		return backend.InTx(ctx, store, func(tx *sql.Tx) (CollectionReceipt, error) {
			active, err := readOpenMechanisms(ctx, tx, place.worldID, layout.Key)
			if err != nil {
				return CollectionReceipt{}, err
			}
			profile, err := backend.LockCharacterInTx(ctx, tx, character.AccountID, character.ID)
			if err != nil {
				return CollectionReceipt{}, err
			}
			return claimCollectionTx(ctx, tx, place, profile.Profile, cache, 1, reachable, active)
		})
	}
	if view := cacheView(firstWorld, owner); !view.Locked || view.Ready {
		t.Fatalf("the closed shared prerequisite permits a personal claim: %+v", view)
	}
	if _, err := claimCache(firstWorld, owner, true); !errors.Is(err, errCollectionLocked) {
		t.Fatalf("claim ignored the closed shared prerequisite: %v", err)
	}
	activated, changed, err := exploration.ActivateWorldObject([]byte(`{}`), layout.Key, cache.RequiresMechanism)
	if err != nil || !changed {
		t.Fatalf("could not prepare authoritative unlock: %t, %v", changed, err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE world_states SET state_data=$2, revision=revision+1 WHERE id=$1`, firstWorld.worldID, activated); err != nil {
		t.Fatal(err)
	}
	if view := cacheView(firstWorld, owner); view.Locked || !view.Ready {
		t.Fatalf("the committed mechanism did not unlock the visible cache: %+v", view)
	}
	if view := cacheView(secondWorld, owner); !view.Locked || view.Ready {
		t.Fatalf("shared unlock escaped its host's world: %+v", view)
	}
	if _, err := claimCache(firstWorld, owner, false); !errors.Is(err, errInteractionOutOfRange) {
		t.Fatalf("unlock bypassed authoritative reachability: %v", err)
	}
	oneCache, err := claimCache(firstWorld, owner, true)
	if err != nil {
		t.Fatal(err)
	}
	twoCache, err := claimCache(firstWorld, visitor, true)
	if err != nil || twoCache.ID == oneCache.ID || twoCache.Item.Key != "ruins-token" {
		t.Fatalf("each eligible account must get one distinct claim: %+v, %v", twoCache, err)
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
