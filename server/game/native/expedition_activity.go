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

func (e *expedition) updateActivity(payload []byte) (bool, error) {
	var update combat.ActivityUpdate
	if err := json.Unmarshal(payload, &update); err != nil || update.Actor == 0 || !e.validActivity(update.Policy) {
		return false, nil
	}
	seat := slices.Index(e.players, update.Actor)
	if seat < 0 {
		return false, nil
	}
	if update.Policy.Revision >= e.activities[seat].Revision {
		if err := e.setGuardStage(update.Policy.GuardStage, update.Policy.Revision); err != nil {
			return false, err
		}
		e.activities[seat] = update.Policy
	}
	return true, nil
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
	return true, e.spawn(seat, profile)
}

func (e *expedition) revivalPosition(command combat.ReviveInPlace) (int, combat.SpawnPosition, bool) {
	seat := slices.Index(e.players, command.Actor)
	if seat < 0 || !e.campaign[seat] || e.revisions[seat] != command.Revision || e.fighters[seat].health != 0 {
		return 0, combat.SpawnPosition{}, false
	}
	if command.Beacon == "" {
		return seat, combat.SpawnPosition{X: e.fighters[seat].x, Z: e.fighters[seat].z}, true
	}
	point, found := e.layout.Revival(command.Beacon)
	if !found || !e.catalog.Walkable(0, point.Position) {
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
