//go:build amd64

package native

import (
	"runtime"
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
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

func (lib *Library) createExpedition(layout *exploration.Layout, rate uint32) uintptr {
	handle, _, _ := lib.expeditionCreateMap.Call(
		uintptr(unsafe.Pointer(&layout.Bounds)), uintptr(unsafe.Pointer(&layout.Camp)), uintptr(layout.DetectionRange),
		uintptr(unsafe.Pointer(unsafe.SliceData(layout.Blockers))), uintptr(len(layout.Blockers)),
		uintptr(unsafe.Pointer(unsafe.SliceData(layout.Guards))), uintptr(len(layout.Guards)), uintptr(rate),
	)
	runtime.KeepAlive(layout)
	return handle
}

func (lib *Library) setExpeditionPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	status, _, _ := lib.expeditionSetPlayer.Call(handle, uintptr(seat), uintptr(unsafe.Pointer(profile)))
	return int32(status)
}

func (lib *Library) readExpedition(handle uintptr, frame *expeditionFrame) int32 {
	status, _, _ := lib.expeditionState.Call(handle, uintptr(unsafe.Pointer(frame)))
	return int32(status)
}

func (lib *Library) stepExpedition(handle uintptr, commands *[ExpeditionPlayerCapacity]expeditionCommand, frame *expeditionFrame) int32 {
	status, _, _ := lib.expeditionStep.Call(handle, uintptr(unsafe.Pointer(commands)), uintptr(unsafe.Pointer(frame)))
	return int32(status)
}
