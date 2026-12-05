//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/binary"
	"encoding/json"
	"testing"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/game/projectile"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func TestExpeditionPassageCarriesWoundsAndCooldownsOnDestinationClock(t *testing.T) {
	lib := expeditionLibrary(t)
	source := residencyWorld(t, lib, residencyLayout(0))
	destination := residencyWorld(t, lib, residencyLayout(0))
	if err := destination.SetTickRate(30); err != nil {
		t.Fatal(err)
	}
	const sourceActor, targetActor netcode.ActorID = 7, 11
	sourceInput := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: sourceActor, Join: true}},
		Players: []netcode.PlayerInput{{Actor: sourceActor, Observing: true}},
	}
	residencyStep(t, source, sourceInput)
	if status := source.lib.restoreExpeditionPlayer(source.handle, 0, 63, 32); status != 0 {
		t.Fatalf("could not set up authoritative source vitals: %v", status)
	}
	sourceInput.Seats = nil
	sourceInput.Commands = []netcode.Command{
		{Actor: sourceActor, Kind: ArenaAttackBuff, Payload: binary.LittleEndian.AppendUint32(nil, source.revisions[0])},
		{Actor: sourceActor, Kind: ExpeditionBow, Payload: passageTestBow(source.revisions[0])},
	}
	before := residencyActor(t, residencyStep(t, source, sourceInput), sourceActor)
	if combat.ReadView(before).GetHealth() != 63 || len(before.Statuses) != 1 || len(source.projectiles.flights) != 1 {
		t.Fatalf("source must be wounded, buffed and have an active projectile: actor=%+v", before)
	}
	data, err := source.CaptureSeatTransfer(sourceActor)
	if err != nil {
		t.Fatal(err)
	}
	var travel combat.PassageCombat
	if err := json.Unmarshal(data, &travel); err != nil {
		t.Fatal(err)
	}
	if travel.Health != 63 || travel.TickRate != 60 || travel.MeleeWait != 31 || travel.ProjectileWait[ExpeditionBow] != 60 {
		t.Fatalf("wrong authoritative departure snapshot: %+v", travel)
	}
	// Move this clock away from room creation to exercise remaining-time
	// conversion rather than copying the source's absolute tick numbers.
	for range 71 {
		residencyStep(t, destination, netcode.TickInput{})
	}
	admission, err := json.Marshal(combat.PlayerProfile{Passage: &travel})
	if err != nil {
		t.Fatal(err)
	}
	destinationInput := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: targetActor, Join: true, Initial: admission}},
		Players: []netcode.PlayerInput{{Actor: targetActor, Observing: true}},
	}
	after := residencyActor(t, residencyStep(t, destination, destinationInput), targetActor)
	view := combat.ReadView(after)
	if view.GetHealth() != 63 || view.GetAttackReadyTick() != 87 || view.GetAttackImpactTick() != 0 || len(after.Statuses) != 0 {
		t.Fatalf("invalid arrival combat state: %+v, status %v", view, after.Statuses)
	}
	if cooldown := destination.projectiles.states[ExpeditionBow][0].ready; cooldown != 101 {
		t.Fatalf("bow wait was not preserved on its destination clock: %+v", cooldown)
	}
	destinationInput.Seats = nil
	destinationInput.Commands = []netcode.Command{{Actor: targetActor, Kind: ExpeditionBow, Payload: passageTestBow(destination.revisions[0])}}
	for destination.tick < 100 {
		frame := residencyStep(t, destination, destinationInput)
		if frame.CommandApplied[0] {
			t.Fatal("an early bow action bypassed the restored cooldown")
		}
	}
	if !residencyStep(t, destination, destinationInput).CommandApplied[0] {
		t.Fatal("the transferred cooldown did not release on the expected tick")
	}
	frame := residencyStep(t, source, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: sourceActor}}})
	if len(source.projectiles.flights) != 1 || !frame.PendingWorldWork || source.projectiles.states[ExpeditionBow][0] != (projectileSkillState{}) {
		t.Fatal("seat departure did not retain only the released arrow in the source room")
	}
}

func TestExpeditionPassageKeepsChargedCooldownWithoutTransferringFlight(t *testing.T) {
	lib := expeditionLibrary(t)
	source := residencyWorld(t, lib, residencyLayout(0))
	destination := residencyWorld(t, lib, residencyLayout(0))
	if err := destination.SetTickRate(30); err != nil {
		t.Fatal(err)
	}
	const sourceActor, targetActor netcode.ActorID = 7, 11
	sourceInput := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: sourceActor, Join: true, Initial: []byte(`{"projectile_actions":[9]}`)}},
		Players: []netcode.PlayerInput{{Actor: sourceActor, Observing: true}},
	}
	residencyStep(t, source, sourceInput)
	sourceInput.Seats = nil
	sourceInput.Commands = []netcode.Command{{Actor: sourceActor, Kind: ExpeditionChargedBow, Sequence: 1,
		Payload: append(passageTestBow(source.revisions[0]), combat.ChargePress)}}
	if !residencyStep(t, source, sourceInput).CommandApplied[0] {
		t.Fatal("the source actor could not start charging")
	}
	charging, err := source.CaptureSeatTransfer(sourceActor)
	if err != nil {
		t.Fatal(err)
	}
	var travel combat.PassageCombat
	if err := json.Unmarshal(charging, &travel); err != nil || travel.ProjectileWait[ExpeditionChargedBow] != 0 {
		t.Fatalf("a pending windup started a transferred cooldown: %+v, %v", travel, err)
	}
	sourceInput.Commands = nil
	for range source.TickRate() {
		residencyStep(t, source, sourceInput)
	}
	if len(source.projectiles.flights) != 0 {
		t.Fatal("the source released while the button was held")
	}
	sourceInput.Commands = []netcode.Command{{Actor: sourceActor, Kind: ExpeditionChargedBow, Sequence: 2,
		Payload: append(passageTestBow(source.revisions[0]), combat.ChargeRelease)}}
	if !residencyStep(t, source, sourceInput).CommandApplied[0] {
		t.Fatal("the source could not release its held cast")
	}
	if len(source.projectiles.flights) != 1 {
		t.Fatal("the source actor did not release its charge")
	}
	data, err := source.CaptureSeatTransfer(sourceActor)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &travel); err != nil {
		t.Fatal(err)
	}
	if travel.TickRate != 60 || travel.ProjectileWait[ExpeditionChargedBow] != 480 || travel.ProjectileWait[ExpeditionBow] != 0 {
		t.Fatalf("charged cooldown was not captured independently: %+v", travel)
	}
	admission, err := json.Marshal(combat.PlayerProfile{ProjectileActions: []uint32{ExpeditionChargedBow}, Passage: &travel})
	if err != nil {
		t.Fatal(err)
	}
	for range 11 {
		residencyStep(t, destination, netcode.TickInput{})
	}
	destinationInput := netcode.TickInput{
		Seats:   []netcode.SeatChange{{Actor: targetActor, Join: true, Initial: admission}},
		Players: []netcode.PlayerInput{{Actor: targetActor, Observing: true}},
	}
	arrival := residencyStep(t, destination, destinationInput)
	view := combat.ReadView(residencyActor(t, arrival, targetActor))
	if len(view.ProjectileSkills) != 2 || view.ProjectileSkills[1].Action != ExpeditionChargedBow ||
		view.ProjectileSkills[1].ReadyTick != 251 || len(view.Charges) != 0 || len(destination.projectiles.flights) != 0 {
		t.Fatalf("destination did not restore only the charged cooldown: %+v", view)
	}
	destinationInput.Seats = nil
	command := netcode.Command{Actor: targetActor, Kind: ExpeditionChargedBow, Payload: passageTestBow(destination.revisions[0])}
	for destination.tick < 249 {
		residencyStep(t, destination, destinationInput)
	}
	destinationInput.Commands = []netcode.Command{command}
	if residencyStep(t, destination, destinationInput).CommandApplied[0] {
		t.Fatal("the charged cooldown expired one tick early after crossing")
	}
	if !residencyStep(t, destination, destinationInput).CommandApplied[0] {
		t.Fatal("the charged cooldown did not expire on the destination's clock")
	}
	frame := residencyStep(t, source, netcode.TickInput{Seats: []netcode.SeatChange{{Actor: sourceActor}}})
	if len(source.projectiles.flights) != 1 || !frame.PendingWorldWork {
		t.Fatal("the released charged flight disappeared from the source room")
	}
}

func passageTestBow(revision uint32) []byte {
	return projectile.AppendPoint(binary.LittleEndian.AppendUint32(nil, revision), projectile.Point{Z: -1})
}
