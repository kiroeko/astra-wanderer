package game

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/game/formations"
	gamehome "github.com/kiroeko/astra-wanderer/server/game/home"
	"github.com/kiroeko/astra-wanderer/server/game/roles"
	"github.com/kiroeko/astra-wanderer/server/game/spatial"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
	"github.com/kiroeko/astra-wanderer/server/platform/services/economy/assets"
)

func TestPostgresCharacterGrowthReplaysCommittedRoomProjection(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	formation, err := formations.Read(ctx, store.DB(), owner.AccountID, "")
	if err != nil {
		t.Fatal(err)
	}
	seat := &questEntryTestRoom{profile: owner, member: RoomObservation{
		ID: "growth-recovery", Mode: save.WorldMode, WorldID: save.WorldID, Personal: true, HasActor: true,
		Actor: netcode.ActorState{ControlledBy: 1},
	}}
	prepares, applies := 0, 0
	s.SignalRoom = func(_ context.Context, room, signal string, payload []byte) ([]byte, error) {
		command, valid := combat.DecodeGrowthCommand(payload)
		if !valid || room != seat.member.ID || signal != combat.GrowthSignal {
			t.Fatalf("wrong growth signal: %s %s", room, payload)
		}
		switch command.Phase {
		case "prepare":
			prepares++
			return json.Marshal(combat.GrowthSnapshot{ID: formation.ID, Active: owner.ID, Slots: []string{owner.ID},
				Health: map[string]int32{owner.ID: 137}})
		case "apply":
			applies++
			member := command.Formation.Members[0]
			if command.Formation.Revision == 0 || command.Heal != owner.ID || *member.Profile.Attributes.MaxHealth != 205 ||
				member.Profile.Health == nil || *member.Profile.Health != 205 {
				t.Fatalf("wrong persisted formation projection: %+v", command)
			}
			if applies == 1 {
				return nil, context.DeadlineExceeded
			}
			if applies == 2 {
				return []byte(combat.ProjectionBusy), netcode.ErrSignalRejected
			}
			return nil, nil
		default:
			t.Fatalf("unexpected growth signal phase: %+v", command)
			return nil, nil
		}
	}
	bag, err := assets.NewRepository(store.DB(), assets.GoldCurrency)
	if err != nil {
		t.Fatal(err)
	}
	book := assets.ItemStack{Key: "character-exp-large", Quantity: 1}
	if err := bag.CreditReward(ctx, owner.ID, "test", "live-growth", assets.WalletAmounts{assets.GoldCurrency: 10}, book); err != nil {
		t.Fatal(err)
	}
	request := growthRequest{Character: owner.ID, Operation: "experience", Materials: []assets.ItemStack{book}}
	if _, err := s.executeGrowth(ctx, owner.AccountID, "room-growth", request, growthAuthority{seat: seat}); !errors.Is(err, errGrowthPublication) {
		t.Fatalf("committed growth returned an ambiguous failure: %v", err)
	}
	rooms := []string{seat.member.ID}
	pending, err := formations.PendingProjections(ctx, store.DB(), rooms, s.questHost)
	if err != nil || len(pending) != 1 {
		t.Fatalf("committed growth did not leave a recoverable projection: %+v (%v)", pending, err)
	}
	if err := s.syncFormationProjection(ctx, store.DB(), seat.member.ID, owner.AccountID); !errors.Is(err, netcode.ErrSignalRejected) {
		t.Fatalf("a temporarily busy room acknowledged its growth update: %v", err)
	}
	replay, err := s.executeGrowth(ctx, owner.AccountID, "room-growth", request, growthAuthority{seat: seat})
	var view growthView
	if err != nil || json.Unmarshal(replay, &view) != nil || view.Level != 2 || prepares != 1 || applies != 3 {
		t.Fatalf("retry repeated growth or failed to republish: %s (%v) prepares=%d applies=%d", replay, err, prepares, applies)
	}
	pending, err = formations.PendingProjections(ctx, store.DB(), rooms, s.questHost)
	if err != nil || len(pending) != 0 {
		t.Fatalf("room acknowledgment did not settle the outbox: %+v (%v)", pending, err)
	}
	wallet, err := assets.ReadWallet(ctx, store.DB(), owner.ID)
	if err != nil || wallet[assets.GoldCurrency] != 5 {
		t.Fatalf("retry charged a second time: %+v (%v)", wallet, err)
	}
}

func TestPostgresHomeAffinityDeviceUsesAuthoritativeRangeAndCooldown(t *testing.T) {
	store := testStore(t)
	s, owner, save := progressionFixture(t, store)
	ctx := t.Context()
	home := s.layouts["forest-home"]
	device := exploration.AffinityDevice{Key: "bench", Name: "Bench", Position: spatial.Point{}, Radius: 500, Experience: 60, CooldownSeconds: 3600}
	home.AffinityDevices = []exploration.AffinityDevice{device}
	seat := &questEntryTestRoom{profile: owner, member: RoomObservation{
		ID: "home-affinity", Mode: home.Key, WorldID: save.WorldID, Personal: true, HasActor: true, Actor: netcode.ActorState{X: 1000},
	}}
	request := growthRequest{Character: owner.ID, Operation: "affinity-device", Item: device.Key}
	call := func(key string) (roles.AffinityView, error) {
		raw, err := s.executeGrowth(ctx, owner.AccountID, key, request, growthAuthority{seat: seat})
		var view roles.AffinityView
		if err == nil {
			err = json.Unmarshal(raw, &view)
		}
		return view, err
	}
	if _, err := call("device-use"); !errors.Is(err, exploration.ErrInteractionOutOfRange) {
		t.Fatalf("distant player used the device: %v", err)
	}
	seat.member.Actor.X = 0
	for range 2 {
		view, err := call("device-use")
		if err != nil || view.Experience != 60 || view.Level != 2 {
			t.Fatalf("home affinity grant did not apply exactly once: %+v (%v)", view, err)
		}
	}
	if _, err := call("device-again"); !errors.Is(err, gamehome.ErrAffinityDeviceCooldown) {
		t.Fatalf("second use escaped the cooldown: %v", err)
	}
}
