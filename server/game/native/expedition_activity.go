//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

package native

import (
	"encoding/json"
	"errors"
	"slices"

	"github.com/kiroeko/astra-wanderer/server/game/combat"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (e *expedition) validActivity(policy combat.ActivityPolicy) bool {
	return (policy.Bounds == nil || policy.Bounds.Valid()) && e.validGuardStage(policy.GuardStage)
}

func (e *expedition) relocatePlayer(payload []byte, players []netcode.PlayerInput) (bool, error) {
	var move combat.PlayerRelocation
	if json.Unmarshal(payload, &move) != nil || move.Actor == 0 || move.Position.Y != 0 {
		return false, nil
	}
	seat := slices.Index(e.players, move.Actor)
	point := combat.SpawnPosition{X: move.Position.X, Z: move.Position.Z}
	if seat < 0 || e.revisions[seat] != move.Revision || e.fighters[seat].health <= 0 ||
		!e.catalog.WalkableWithDoors(0, point, e.worldObjects.active) {
		return false, nil
	}
	if bounds := e.activities[seat].Bounds; bounds != nil && !bounds.Contains(point.X, point.Z) {
		return false, nil
	}
	profile := e.profiles[seat]
	profile.fields |= nativeProfilePosition
	profile.x, profile.z = point.X, point.Z
	fighter := e.fighters[seat]
	var melee netcode.Tick
	if fighter.readyTick > e.tick {
		melee = fighter.readyTick - e.tick
	}
	if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
		return false, errors.New("cannot remove actor for relocation")
	}
	if err := e.spawn(seat, profile); err != nil {
		return false, err
	}
	if e.lib.restoreExpeditionPlayer(e.handle, seat, fighter.health, melee) != 0 {
		return false, errors.New("cannot restore actor after relocation")
	}
	for i := range players {
		if players[i].Actor == move.Actor {
			players[i].Move = netcode.Direction{}
		}
	}
	return true, nil
}

func (e *expedition) updateActivity(payload []byte, admissions *[]netcode.SeatChange) (netcode.RoomSignalResult, error) {
	rejected := netcode.RoomSignalResult{Rejected: true}
	var update combat.ActivityUpdate
	if err := json.Unmarshal(payload, &update); err != nil || update.Seat == 0 || !e.validActivity(update.Policy) {
		return rejected, nil
	}
	seat := slices.Index(e.players, update.Seat)
	if seat < 0 {
		return e.updatePendingActivity(update, admissions)
	}
	if update.Landing != nil && update.Policy.Revision > e.activities[seat].Revision {
		point := combat.SpawnPosition{X: update.Landing.X, Z: update.Landing.Z}
		if update.Landing.Y != 0 || !e.catalog.WalkableWithDoors(0, point, e.worldObjects.active) {
			return rejected, nil
		}
		health := e.fighters[seat].health
		if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
			return rejected, errors.New("cannot remove actor for task return")
		}
		profile := e.profiles[seat]
		profile.fields |= nativeProfilePosition
		profile.x, profile.z = point.X, point.Z
		if err := e.spawn(seat, profile); err != nil {
			return rejected, err
		}
		if e.lib.restoreExpeditionPlayer(e.handle, seat, health, 0) != 0 {
			return rejected, errors.New("cannot restore actor health for task return")
		}
		e.fighters[seat].x, e.fighters[seat].z = point.X, point.Z
	}
	if update.Policy.Revision >= e.activities[seat].Revision {
		if err := e.setGuardStage(update.Policy.GuardStage, update.Policy.Revision); err != nil {
			return rejected, err
		}
		e.activities[seat] = update.Policy
	}
	return netcode.RoomSignalResult{}, nil
}

func (e *expedition) updatePendingActivity(update combat.ActivityUpdate, admissions *[]netcode.SeatChange) (netcode.RoomSignalResult, error) {
	index := slices.IndexFunc(*admissions, func(change netcode.SeatChange) bool {
		return change.Join && change.Actor == update.Seat
	})
	if index < 0 {
		return combat.ProjectionSeatGone(), nil
	}
	var profile combat.PlayerProfile
	if initial := (*admissions)[index].Initial; len(initial) != 0 {
		if err := json.Unmarshal(initial, &profile); err != nil {
			return netcode.RoomSignalResult{}, err
		}
	}
	if profile.Activity != nil && profile.Activity.Revision > update.Policy.Revision {
		return netcode.RoomSignalResult{}, nil
	}
	profile.Activity = &update.Policy
	if update.Landing != nil {
		profile.Spawn = &combat.SpawnPosition{X: update.Landing.X, Z: update.Landing.Z}
		profile.SpawnY = update.Landing.Y
	}
	initial, err := json.Marshal(profile)
	if err != nil {
		return netcode.RoomSignalResult{}, err
	}
	if err := e.setGuardStage(update.Policy.GuardStage, update.Policy.Revision); err != nil {
		return netcode.RoomSignalResult{}, err
	}
	// The signal and original admission are recorded separately for replay.
	*admissions = slices.Clone(*admissions)
	(*admissions)[index].Initial = initial
	return netcode.RoomSignalResult{}, nil
}

func (e *expedition) reviveInPlace(payload []byte) (bool, error) {
	var command combat.ReviveInPlace
	if err := json.Unmarshal(payload, &command); err != nil || command.Actor == 0 {
		return false, nil
	}
	seat, position, valid := e.revivalPosition(command)
	if !valid {
		return false, nil
	}
	profile := e.profiles[seat]
	profile.fields |= nativeProfilePosition
	profile.x, profile.z = position.X, position.Z
	if e.lib.setExpeditionPlayer(e.handle, seat, nil) != 0 {
		return false, errors.New("cannot clear the defeated expedition actor")
	}
	e.projectiles.clearSeat(seat)
	if err := e.spawn(seat, profile); err != nil {
		return false, err
	}
	if command.Accident != "" && e.lib.restoreExpeditionPlayer(e.handle, seat, combat.AccidentRecoveryHealth(e.fighters[seat].maxHealth), 0) != 0 {
		return false, errors.New("cannot restore the explorer after an accident")
	}
	return true, nil
}

func (e *expedition) revivalPosition(command combat.ReviveInPlace) (int, combat.SpawnPosition, bool) {
	seat := slices.Index(e.players, command.Actor)
	if seat < 0 || !e.campaign[seat] || e.revisions[seat] != command.Revision {
		return 0, combat.SpawnPosition{}, false
	}
	if command.Accident != "" {
		if command.Landing == nil || command.Landing.Y != 0 || command.Beacon != "" {
			return 0, combat.SpawnPosition{}, false
		}
		p := *command.Landing
		point := combat.SpawnPosition{X: p.X, Z: p.Z}
		bounds := e.activities[seat].Bounds
		valid := e.catalog.WalkableWithDoors(0, point, e.worldObjects.active) &&
			(bounds == nil || bounds.Contains(point.X, point.Z))
		return seat, point, valid
	}
	if e.fighters[seat].health != 0 || command.Landing != nil {
		return 0, combat.SpawnPosition{}, false
	}
	if command.Beacon == "" {
		return seat, combat.SpawnPosition{X: e.fighters[seat].x, Z: e.fighters[seat].z}, true
	}
	point, found := e.layout.Revival(command.Beacon)
	if !found || !point.Unlocked(e.beaconUnlocks) || !e.catalog.WalkableWithDoors(0, point.Position, e.worldObjects.active) {
		return 0, combat.SpawnPosition{}, false
	}
	if bounds := e.activities[seat].Bounds; bounds != nil && !bounds.Contains(point.Position.X, point.Position.Z) {
		return 0, combat.SpawnPosition{}, false
	}
	return seat, point.Position, true
}

func (e *expedition) activityMovement(seat int, move netcode.Direction) netcode.Direction {
	bounds := e.activities[seat].Bounds
	if bounds == nil {
		return move
	}
	player := e.fighters[seat]
	if player.maxHealth == 0 {
		return netcode.Direction{}
	}
	// The full movement speed bounds each axis even when the native solver
	// normalizes the diagonal or slides along an obstacle.
	if x := player.x + move.X*player.speed; move.X < 0 && x < bounds.Min.X || move.X > 0 && x > bounds.Max.X {
		move.X = 0
	}
	if z := player.z + move.Z*player.speed; move.Z < 0 && z < bounds.Min.Z || move.Z > 0 && z > bounds.Max.Z {
		move.Z = 0
	}
	return move
}
