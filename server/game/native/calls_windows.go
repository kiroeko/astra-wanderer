//go:build amd64

package native

import (
	"runtime"
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
)

func (lib *Library) createArena(rate uint32) uintptr {
	handle, _, _ := lib.arenaCreate.Call(uintptr(rate))
	return handle
}

func (lib *Library) destroyWorld(handle uintptr) { lib.arenaDestroy.Call(handle) }

func (lib *Library) spawnArenaPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	status, _, _ := lib.arenaSpawn.Call(handle, uintptr(seat), uintptr(unsafe.Pointer(profile)))
	return int32(status)
}

func (lib *Library) removeArenaPlayer(handle uintptr, seat int) int32 {
	status, _, _ := lib.arenaSetPlayer.Call(handle, uintptr(seat), 0)
	return int32(status)
}

func (lib *Library) readArena(handle uintptr, frame *arenaFrame) int32 {
	status, _, _ := lib.arenaState.Call(handle, uintptr(unsafe.Pointer(frame)))
	return int32(status)
}

func (lib *Library) stepArena(handle uintptr, commands *[ArenaPlayerCapacity]playerCommand, frame *arenaFrame) int32 {
	status, _, _ := lib.arenaStep.Call(handle, uintptr(unsafe.Pointer(commands)), uintptr(unsafe.Pointer(frame)))
	return int32(status)
}

func (lib *Library) saveCombat(handle uintptr, data []byte) int32 {
	status, _, _ := lib.combatSave.Call(handle, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)))
	runtime.KeepAlive(data)
	return int32(status)
}

func (lib *Library) restoreCombat(handle uintptr, data []byte) int32 {
	status, _, _ := lib.combatRestore.Call(handle, uintptr(unsafe.Pointer(unsafe.SliceData(data))), uintptr(len(data)))
	runtime.KeepAlive(data)
	return int32(status)
}

func (lib *Library) readCombatAttributes(handle uintptr, seat int, names []nativeAttributeName, values []nativeAttributeValue) int32 {
	status, _, _ := lib.combatAttributes.Call(handle, uintptr(seat),
		uintptr(unsafe.Pointer(unsafe.SliceData(names))), uintptr(unsafe.Pointer(unsafe.SliceData(values))), uintptr(len(names)))
	runtime.KeepAlive(names)
	runtime.KeepAlive(values)
	return int32(status)
}

func (lib *Library) createExpedition(layout *exploration.Layout, rate uint32, seats int) uintptr {
	handle, _, _ := lib.expeditionCreateMap.Call(
		uintptr(unsafe.Pointer(&layout.Bounds)), uintptr(unsafe.Pointer(&layout.Camp)), uintptr(layout.DetectionRange),
		uintptr(rate), uintptr(seats),
	)
	runtime.KeepAlive(layout)
	return handle
}

func (lib *Library) setExpeditionCollision(handle uintptr, blocks []exploration.Rect, cellSize int32) int32 {
	status, _, _ := lib.expeditionSetCollision.Call(handle, uintptr(unsafe.Pointer(unsafe.SliceData(blocks))), uintptr(len(blocks)), uintptr(cellSize))
	runtime.KeepAlive(blocks)
	return int32(status)
}

func (lib *Library) stepMapMove(current exploration.Point, dx, dz, speed int32, bounds exploration.Rect,
	blocks []exploration.Rect) (next exploration.Point, ok bool) {
	status, _, _ := lib.mapMove.Call(uintptr(current.X), uintptr(current.Z), uintptr(dx), uintptr(dz), uintptr(speed),
		uintptr(unsafe.Pointer(&bounds)), uintptr(unsafe.Pointer(unsafe.SliceData(blocks))), uintptr(len(blocks)),
		uintptr(unsafe.Pointer(&next.X)), uintptr(unsafe.Pointer(&next.Z)))
	runtime.KeepAlive(blocks)
	return next, int32(status) == 0
}

func (lib *Library) wakeExpeditionNPC(handle uintptr, code uint32, spawn exploration.Point) int32 {
	status, _, _ := lib.expeditionWake.Call(handle, uintptr(code), uintptr(spawn.X), uintptr(spawn.Z))
	return int32(status)
}

func (lib *Library) setExpeditionNPCProfile(handle uintptr, code uint32, profile *nativePlayerProfile) int32 {
	status, _, _ := lib.expeditionNPCProfile.Call(handle, uintptr(code), uintptr(unsafe.Pointer(profile)))
	runtime.KeepAlive(profile)
	return int32(status)
}

func (lib *Library) setEncounterStrength(handle uintptr, level, health, damage uint32) int32 {
	status, _, _ := lib.expeditionEncounterStrength.Call(handle, uintptr(level), uintptr(health), uintptr(damage))
	return int32(status)
}

func (lib *Library) sleepExpeditionNPC(handle uintptr, code uint32) int32 {
	status, _, _ := lib.expeditionSleep.Call(handle, uintptr(code))
	return int32(status)
}

func (lib *Library) parkExpeditionNPC(handle uintptr, code uint32) int32 {
	status, _, _ := lib.expeditionPark.Call(handle, uintptr(code))
	return int32(status)
}

func (lib *Library) resetExpeditionNPC(handle uintptr, code uint32, spawn exploration.Point, keepAwake uint32) int32 {
	status, _, _ := lib.expeditionReset.Call(handle, uintptr(code), uintptr(spawn.X), uintptr(spawn.Z), uintptr(keepAwake))
	return int32(status)
}

func (lib *Library) damageExpeditionNPC(handle uintptr, source, target uint32, damage int32) int32 {
	status, _, _ := lib.expeditionDamage.Call(handle, uintptr(source), uintptr(target), uintptr(damage))
	return int32(status)
}

func (lib *Library) setExpeditionPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	status, _, _ := lib.expeditionSetPlayer.Call(handle, uintptr(seat), uintptr(unsafe.Pointer(profile)))
	return int32(status)
}

func (lib *Library) restoreExpeditionPlayer(handle uintptr, seat int, health int32, meleeWait netcode.Tick) int32 {
	status, _, _ := lib.expeditionRestorePlayer.Call(handle, uintptr(seat), uintptr(health), uintptr(meleeWait))
	return int32(status)
}

func (lib *Library) recoverExpeditionPlayer(handle uintptr, seat int, amount int32) int32 {
	status, _, _ := lib.expeditionRecoverPlayer.Call(handle, uintptr(seat), uintptr(amount))
	return int32(status)
}

func (lib *Library) setExpeditionSafeZones(handle uintptr, zones []nativeSafeZone) int32 {
	status, _, _ := lib.expeditionSetSafeZones.Call(handle, uintptr(unsafe.Pointer(unsafe.SliceData(zones))), uintptr(len(zones)))
	return int32(status)
}

func (lib *Library) readExpedition(handle uintptr, frame *expeditionFrame,
	fighters []fighterView, applied []uint32, npcs []expeditionNPC, events []arenaEvent) int32 {
	status, _, _ := lib.expeditionState.Call(handle, uintptr(unsafe.Pointer(frame)),
		uintptr(unsafe.Pointer(unsafe.SliceData(fighters))), uintptr(unsafe.Pointer(unsafe.SliceData(applied))), uintptr(len(fighters)),
		uintptr(unsafe.Pointer(unsafe.SliceData(npcs))), uintptr(len(npcs)),
		uintptr(unsafe.Pointer(unsafe.SliceData(events))), uintptr(len(events)))
	runtime.KeepAlive(fighters)
	runtime.KeepAlive(applied)
	runtime.KeepAlive(npcs)
	runtime.KeepAlive(events)
	return int32(status)
}

func (lib *Library) stepExpedition(handle uintptr, commands []expeditionCommand, frame *expeditionFrame,
	fighters []fighterView, applied []uint32, npcs []expeditionNPC, events []arenaEvent) int32 {
	status, _, _ := lib.expeditionStep.Call(handle, uintptr(unsafe.Pointer(unsafe.SliceData(commands))), uintptr(unsafe.Pointer(frame)),
		uintptr(unsafe.Pointer(unsafe.SliceData(fighters))), uintptr(unsafe.Pointer(unsafe.SliceData(applied))), uintptr(len(fighters)),
		uintptr(unsafe.Pointer(unsafe.SliceData(npcs))), uintptr(len(npcs)),
		uintptr(unsafe.Pointer(unsafe.SliceData(events))), uintptr(len(events)))
	runtime.KeepAlive(commands)
	runtime.KeepAlive(fighters)
	runtime.KeepAlive(applied)
	runtime.KeepAlive(npcs)
	runtime.KeepAlive(events)
	return int32(status)
}
