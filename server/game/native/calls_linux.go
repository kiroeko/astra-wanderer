//go:build (amd64 || arm64) && cgo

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
static int32_t read_combat_attributes(void *fn, uintptr_t handle, uint32_t seat, const AstraAttributeName *names,
                                     AstraAttributeValue *values, uint32_t count) {
	return CALL(astra_combat_read_attributes, fn, (void *)handle, seat, names, values, count);
}
static uintptr_t create_expedition(void *fn, const AstraMapRect *bounds, const AstraMapPoint *camp, int32_t detection,
                                  uint32_t rate, uint32_t seats) {
	return (uintptr_t)CALL(astra_expedition_create, fn, bounds, camp, detection, rate, seats);
}
static int32_t set_expedition_collision(void *fn, uintptr_t handle, const AstraMapRect *blocks, uint32_t count, int32_t cell_size) {
	return CALL(astra_expedition_set_collision, fn, (void *)handle, blocks, count, cell_size);
}
static int32_t step_map_move(void *fn, int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                            const AstraMapRect *bounds, const AstraMapRect *blocks, uint32_t count, int32_t *next_x, int32_t *next_z) {
	return CALL(astra_step_map_move, fn, x, z, dx, dz, speed, bounds, blocks, count, next_x, next_z);
}
static int32_t wake_expedition_npc(void *fn, uintptr_t handle, uint32_t code, int32_t x, int32_t z) {
	return CALL(astra_expedition_wake_npc, fn, (void *)handle, code, x, z);
}
static int32_t set_expedition_npc_profile(void *fn, uintptr_t handle, uint32_t code, const AstraPlayerProfile *profile) {
	return CALL(astra_expedition_set_npc_profile, fn, (void *)handle, code, profile);
}
static int32_t set_encounter_strength(void *fn, uintptr_t handle, uint32_t level, uint32_t health, uint32_t damage) {
	return CALL(astra_expedition_set_encounter_strength, fn, (void *)handle, level, health, damage);
}
static int32_t sleep_expedition_npc(void *fn, uintptr_t handle, uint32_t code) {
	return CALL(astra_expedition_sleep_npc, fn, (void *)handle, code);
}
static int32_t park_expedition_npc(void *fn, uintptr_t handle, uint32_t code) {
	return CALL(astra_expedition_park_npc, fn, (void *)handle, code);
}
static int32_t reset_expedition_npc(void *fn, uintptr_t handle, uint32_t code, int32_t x, int32_t z, uint32_t keep_awake) {
	return CALL(astra_expedition_reset_npc, fn, (void *)handle, code, x, z, keep_awake);
}
static int32_t damage_expedition_npc(void *fn, uintptr_t handle, uint32_t source, uint32_t target, int32_t damage) {
	return CALL(astra_expedition_damage_npc, fn, (void *)handle, source, target, damage);
}
static int32_t set_expedition_player(void *fn, uintptr_t handle, uint32_t seat, const AstraPlayerProfile *profile) {
	return CALL(astra_expedition_set_player, fn, (void *)handle, seat, profile);
}
static int32_t restore_expedition_player(void *fn, uintptr_t handle, uint32_t seat, int32_t health, uint64_t melee_wait) {
	return CALL(astra_expedition_restore_player, fn, (void *)handle, seat, health, melee_wait);
}
static int32_t recover_expedition_player(void *fn, uintptr_t handle, uint32_t seat, int32_t amount) {
	return CALL(astra_expedition_recover_player, fn, (void *)handle, seat, amount);
}
static int32_t set_expedition_safe_zones(void *fn, uintptr_t handle, const AstraSafeZone *zones, uint32_t count) {
	return CALL(astra_expedition_set_safe_zones, fn, (void *)handle, zones, count);
}
static int32_t read_expedition(void *fn, uintptr_t handle, AstraExpeditionFrame *frame,
                               AstraFighterView *players, uint32_t *applied, uint32_t seats, AstraExpeditionNPC *npcs, uint32_t capacity,
                               AstraCombatEvent *events, uint32_t event_capacity) {
	return CALL(astra_expedition_read_frame, fn, (void *)handle, frame, players, applied, seats, npcs, capacity, events, event_capacity);
}
static int32_t step_expedition(void *fn, uintptr_t handle, const AstraExpeditionCommand *commands,
                               AstraExpeditionFrame *frame, AstraFighterView *players, uint32_t *applied, uint32_t seats,
                               AstraExpeditionNPC *npcs, uint32_t capacity, AstraCombatEvent *events, uint32_t event_capacity) {
	return CALL(astra_expedition_step_frame, fn, (void *)handle, commands, frame, players, applied, seats, npcs, capacity, events, event_capacity);
}
*/
import "C"

import (
	"unsafe"

	"github.com/kiroeko/astra-wanderer/server/game/exploration"
	"github.com/kiroeko/astra-wanderer/server/platform/core/netcode"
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

func (lib *Library) readCombatAttributes(handle uintptr, seat int, names []nativeAttributeName, values []nativeAttributeValue) int32 {
	return int32(C.read_combat_attributes(lib.combatAttributes, C.uintptr_t(handle), C.uint32_t(seat),
		(*C.AstraAttributeName)(unsafe.Pointer(unsafe.SliceData(names))),
		(*C.AstraAttributeValue)(unsafe.Pointer(unsafe.SliceData(values))), C.uint32_t(len(names))))
}

func (lib *Library) createExpedition(layout *exploration.Layout, rate uint32, seats int) uintptr {
	return uintptr(C.create_expedition(lib.expeditionCreateMap,
		(*C.AstraMapRect)(unsafe.Pointer(&layout.Bounds)), (*C.AstraMapPoint)(unsafe.Pointer(&layout.Camp)), C.int32_t(layout.DetectionRange),
		C.uint32_t(rate), C.uint32_t(seats)))
}

func (lib *Library) setExpeditionCollision(handle uintptr, blocks []exploration.Rect, cellSize int32) int32 {
	return int32(C.set_expedition_collision(lib.expeditionSetCollision, C.uintptr_t(handle),
		(*C.AstraMapRect)(unsafe.Pointer(unsafe.SliceData(blocks))), C.uint32_t(len(blocks)), C.int32_t(cellSize)))
}

func (lib *Library) stepMapMove(current exploration.Point, dx, dz, speed int32, bounds exploration.Rect,
	blocks []exploration.Rect) (next exploration.Point, ok bool) {
	status := C.step_map_move(lib.mapMove, C.int32_t(current.X), C.int32_t(current.Z), C.int32_t(dx), C.int32_t(dz), C.int32_t(speed),
		(*C.AstraMapRect)(unsafe.Pointer(&bounds)), (*C.AstraMapRect)(unsafe.Pointer(unsafe.SliceData(blocks))), C.uint32_t(len(blocks)),
		(*C.int32_t)(unsafe.Pointer(&next.X)), (*C.int32_t)(unsafe.Pointer(&next.Z)))
	return next, status == 0
}

func (lib *Library) wakeExpeditionNPC(handle uintptr, code uint32, spawn exploration.Point) int32 {
	return int32(C.wake_expedition_npc(lib.expeditionWake, C.uintptr_t(handle), C.uint32_t(code), C.int32_t(spawn.X), C.int32_t(spawn.Z)))
}

func (lib *Library) setExpeditionNPCProfile(handle uintptr, code uint32, profile *nativePlayerProfile) int32 {
	return int32(C.set_expedition_npc_profile(lib.expeditionNPCProfile, C.uintptr_t(handle), C.uint32_t(code),
		(*C.AstraPlayerProfile)(unsafe.Pointer(profile))))
}

func (lib *Library) setEncounterStrength(handle uintptr, level, health, damage uint32) int32 {
	return int32(C.set_encounter_strength(lib.expeditionEncounterStrength, C.uintptr_t(handle), C.uint32_t(level), C.uint32_t(health), C.uint32_t(damage)))
}

func (lib *Library) sleepExpeditionNPC(handle uintptr, code uint32) int32 {
	return int32(C.sleep_expedition_npc(lib.expeditionSleep, C.uintptr_t(handle), C.uint32_t(code)))
}

func (lib *Library) parkExpeditionNPC(handle uintptr, code uint32) int32 {
	return int32(C.park_expedition_npc(lib.expeditionPark, C.uintptr_t(handle), C.uint32_t(code)))
}

func (lib *Library) resetExpeditionNPC(handle uintptr, code uint32, spawn exploration.Point, keepAwake uint32) int32 {
	return int32(C.reset_expedition_npc(lib.expeditionReset, C.uintptr_t(handle), C.uint32_t(code),
		C.int32_t(spawn.X), C.int32_t(spawn.Z), C.uint32_t(keepAwake)))
}

func (lib *Library) damageExpeditionNPC(handle uintptr, source, target uint32, damage int32) int32 {
	return int32(C.damage_expedition_npc(lib.expeditionDamage, C.uintptr_t(handle), C.uint32_t(source), C.uint32_t(target), C.int32_t(damage)))
}

func (lib *Library) setExpeditionPlayer(handle uintptr, seat int, profile *nativePlayerProfile) int32 {
	return int32(C.set_expedition_player(lib.expeditionSetPlayer, C.uintptr_t(handle), C.uint32_t(seat),
		(*C.AstraPlayerProfile)(unsafe.Pointer(profile))))
}

func (lib *Library) restoreExpeditionPlayer(handle uintptr, seat int, health int32, meleeWait netcode.Tick) int32 {
	return int32(C.restore_expedition_player(lib.expeditionRestorePlayer, C.uintptr_t(handle), C.uint32_t(seat), C.int32_t(health), C.uint64_t(meleeWait)))
}

func (lib *Library) recoverExpeditionPlayer(handle uintptr, seat int, amount int32) int32 {
	return int32(C.recover_expedition_player(lib.expeditionRecoverPlayer, C.uintptr_t(handle), C.uint32_t(seat), C.int32_t(amount)))
}

func (lib *Library) setExpeditionSafeZones(handle uintptr, zones []nativeSafeZone) int32 {
	return int32(C.set_expedition_safe_zones(lib.expeditionSetSafeZones, C.uintptr_t(handle),
		(*C.AstraSafeZone)(unsafe.Pointer(unsafe.SliceData(zones))), C.uint32_t(len(zones))))
}

func (lib *Library) readExpedition(handle uintptr, frame *expeditionFrame,
	fighters []fighterView, applied []uint32, npcs []expeditionNPC, events []arenaEvent) int32 {
	return int32(C.read_expedition(lib.expeditionState, C.uintptr_t(handle), (*C.AstraExpeditionFrame)(unsafe.Pointer(frame)),
		(*C.AstraFighterView)(unsafe.Pointer(unsafe.SliceData(fighters))), (*C.uint32_t)(unsafe.SliceData(applied)), C.uint32_t(len(fighters)),
		(*C.AstraExpeditionNPC)(unsafe.Pointer(unsafe.SliceData(npcs))), C.uint32_t(len(npcs)),
		(*C.AstraCombatEvent)(unsafe.Pointer(unsafe.SliceData(events))), C.uint32_t(len(events))))
}

func (lib *Library) stepExpedition(handle uintptr, commands []expeditionCommand, frame *expeditionFrame,
	fighters []fighterView, applied []uint32, npcs []expeditionNPC, events []arenaEvent) int32 {
	return int32(C.step_expedition(lib.expeditionStep, C.uintptr_t(handle), (*C.AstraExpeditionCommand)(unsafe.Pointer(unsafe.SliceData(commands))),
		(*C.AstraExpeditionFrame)(unsafe.Pointer(frame)), (*C.AstraFighterView)(unsafe.Pointer(unsafe.SliceData(fighters))),
		(*C.uint32_t)(unsafe.SliceData(applied)), C.uint32_t(len(fighters)),
		(*C.AstraExpeditionNPC)(unsafe.Pointer(unsafe.SliceData(npcs))), C.uint32_t(len(npcs)),
		(*C.AstraCombatEvent)(unsafe.Pointer(unsafe.SliceData(events))), C.uint32_t(len(events))))
}
