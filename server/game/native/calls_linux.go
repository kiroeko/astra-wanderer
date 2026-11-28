//go:build amd64 && cgo

package native

/*
#include "bridge/astra_sim_bridge.h"

#define CALL(name, fn, ...) ((__typeof__(&name))(fn))(__VA_ARGS__)

static uintptr_t create_arena(void *fn, uint32_t rate) {
	return (uintptr_t)CALL(astra_arena_create_at_rate, fn, rate);
}
static void destroy_world(void *fn, uintptr_t handle) {
	CALL(astra_arena_destroy, fn, (void *)handle);
}
static int32_t spawn_arena_player(void *fn, uintptr_t handle, uint32_t seat, const AstraPlayerProfile *profile) {
	return CALL(astra_arena_spawn_player, fn, (void *)handle, seat, profile);
}
static int32_t remove_arena_player(void *fn, uintptr_t handle, uint32_t seat) {
	return CALL(astra_arena_set_player, fn, (void *)handle, seat, 0);
}
static int32_t read_arena(void *fn, uintptr_t handle, AstraArenaFrame *frame) {
	return CALL(astra_arena_state, fn, (void *)handle, frame);
}
static int32_t step_arena(void *fn, uintptr_t handle, const AstraPlayerCommand *commands, AstraArenaFrame *frame) {
	return CALL(astra_arena_step_players, fn, (void *)handle, commands, frame);
}
static int32_t save_combat(void *fn, uintptr_t handle, uint8_t *data, uint32_t capacity) {
	return CALL(astra_combat_save, fn, (void *)handle, data, capacity);
}
static int32_t restore_combat(void *fn, uintptr_t handle, const uint8_t *data, uint32_t length) {
	return CALL(astra_combat_restore, fn, (void *)handle, data, length);
}
static uintptr_t create_expedition(void *fn, const AstraMapRect *bounds, const AstraMapPoint *camp, int32_t detection,
                                  const AstraMapRect *blockers, uint32_t blocker_count, const AstraMapPoint *guards,
                                  uint32_t guard_count, uint32_t rate) {
	return (uintptr_t)CALL(astra_expedition_create_map_at_rate, fn, bounds, camp, detection, blockers, blocker_count, guards, guard_count, rate);
}
static int32_t set_expedition_player(void *fn, uintptr_t handle, uint32_t seat, const AstraPlayerProfile *profile) {
	return CALL(astra_expedition_set_player, fn, (void *)handle, seat, profile);
}
static int32_t read_expedition(void *fn, uintptr_t handle, AstraExpeditionFrame *frame) {
	return CALL(astra_expedition_state, fn, (void *)handle, frame);
}
static int32_t step_expedition(void *fn, uintptr_t handle, const AstraExpeditionCommand *commands, AstraExpeditionFrame *frame) {
	return CALL(astra_expedition_step, fn, (void *)handle, commands, frame);
}
*/
import "C"

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
)

func (lib *Library) createArena(rate uint32) uintptr {
	return uintptr(C.create_arena(lib.arenaCreate, C.uint32_t(rate)))
}

func (lib *Library) destroyWorld(handle uintptr) {
	C.destroy_world(lib.arenaDestroy, C.uintptr_t(handle))
}

func (lib *Library) spawnArenaPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	return int32(C.spawn_arena_player(lib.arenaSpawn, C.uintptr_t(handle), C.uint32_t(seat),
		(*C.AstraPlayerProfile)(unsafe.Pointer(profile))))
}

func (lib *Library) removeArenaPlayer(handle uintptr, seat int) int32 {
	return int32(C.remove_arena_player(lib.arenaSetPlayer, C.uintptr_t(handle), C.uint32_t(seat)))
}

func (lib *Library) readArena(handle uintptr, frame *arenaFrame) int32 {
	return int32(C.read_arena(lib.arenaState, C.uintptr_t(handle), (*C.AstraArenaFrame)(unsafe.Pointer(frame))))
}

func (lib *Library) stepArena(handle uintptr, commands *[ArenaPlayerCapacity]playerCommand, frame *arenaFrame) int32 {
	return int32(C.step_arena(lib.arenaStep, C.uintptr_t(handle), (*C.AstraPlayerCommand)(unsafe.Pointer(commands)),
		(*C.AstraArenaFrame)(unsafe.Pointer(frame))))
}

func (lib *Library) saveCombat(handle uintptr, data []byte) int32 {
	return int32(C.save_combat(lib.combatSave, C.uintptr_t(handle), (*C.uint8_t)(unsafe.SliceData(data)), C.uint32_t(len(data))))
}

func (lib *Library) restoreCombat(handle uintptr, data []byte) int32 {
	return int32(C.restore_combat(lib.combatRestore, C.uintptr_t(handle), (*C.uint8_t)(unsafe.SliceData(data)), C.uint32_t(len(data))))
}

func (lib *Library) createExpedition(layout *exploration.Layout, rate uint32) uintptr {
	return uintptr(C.create_expedition(lib.expeditionCreateMap,
		(*C.AstraMapRect)(unsafe.Pointer(&layout.Bounds)), (*C.AstraMapPoint)(unsafe.Pointer(&layout.Camp)), C.int32_t(layout.DetectionRange),
		(*C.AstraMapRect)(unsafe.Pointer(unsafe.SliceData(layout.Blockers))), C.uint32_t(len(layout.Blockers)),
		(*C.AstraMapPoint)(unsafe.Pointer(unsafe.SliceData(layout.Guards))), C.uint32_t(len(layout.Guards)), C.uint32_t(rate)))
}

func (lib *Library) setExpeditionPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	return int32(C.set_expedition_player(lib.expeditionSetPlayer, C.uintptr_t(handle), C.uint32_t(seat),
		(*C.AstraPlayerProfile)(unsafe.Pointer(profile))))
}

func (lib *Library) readExpedition(handle uintptr, frame *expeditionFrame) int32 {
	return int32(C.read_expedition(lib.expeditionState, C.uintptr_t(handle), (*C.AstraExpeditionFrame)(unsafe.Pointer(frame))))
}

func (lib *Library) stepExpedition(handle uintptr, commands *[ExpeditionPlayerCapacity]expeditionCommand, frame *expeditionFrame) int32 {
	return int32(C.step_expedition(lib.expeditionStep, C.uintptr_t(handle), (*C.AstraExpeditionCommand)(unsafe.Pointer(commands)),
		(*C.AstraExpeditionFrame)(unsafe.Pointer(frame))))
}
