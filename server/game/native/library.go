//go:build (windows && amd64) || (linux && cgo && (amd64 || arm64))

// Package native binds the game's C++ simulation ABI.
package native

import (
	"fmt"

	"github.com/kiroeko/astra-wanderer/server/platform/core/nativeabi"
)

type Library struct {
	combatSave, combatRestore                                        nativeabi.Procedure
	combatAttributes                                                 nativeabi.Procedure
	arenaCreate, arenaDestroy, arenaSetPlayer, arenaState, arenaStep nativeabi.Procedure
	arenaSpawn                                                       nativeabi.Procedure
	expeditionSetPlayer, expeditionState, expeditionStep             nativeabi.Procedure
	expeditionRestorePlayer, expeditionRecoverPlayer                 nativeabi.Procedure
	expeditionCreateMap, expeditionSetCollision                      nativeabi.Procedure
	expeditionSetSafeZones                                           nativeabi.Procedure
	expeditionEncounterStrength                                      nativeabi.Procedure
	expeditionNPCProfile                                             nativeabi.Procedure
	expeditionWake, expeditionSleep, expeditionDamage                nativeabi.Procedure
	expeditionReset, expeditionPark                                  nativeabi.Procedure
	mapMove                                                          nativeabi.Procedure
	cylinderHit, cylinderCross                                       nativeabi.Procedure
	octreeCreate, octreeDestroy, octreeQuery                         nativeabi.Procedure
}

func Load(path string) (*Library, error) {
	lib := &Library{}
	var abi, attackBuffType nativeabi.Procedure
	release, err := nativeabi.Load(path, []nativeabi.Binding{
		{Name: "astra_sim_abi_version", Destination: &abi},
		{Name: "astra_arena_attack_buff_type", Destination: &attackBuffType},
		{Name: "astra_arena_create_at_rate", Destination: &lib.arenaCreate},
		{Name: "astra_arena_destroy", Destination: &lib.arenaDestroy},
		{Name: "astra_arena_set_player", Destination: &lib.arenaSetPlayer},
		{Name: "astra_arena_spawn_player", Destination: &lib.arenaSpawn},
		{Name: "astra_arena_state", Destination: &lib.arenaState},
		{Name: "astra_arena_step_players", Destination: &lib.arenaStep},
		{Name: "astra_combat_save", Destination: &lib.combatSave},
		{Name: "astra_combat_restore", Destination: &lib.combatRestore},
		{Name: "astra_combat_read_attributes", Destination: &lib.combatAttributes},
		{Name: "astra_expedition_create", Destination: &lib.expeditionCreateMap},
		{Name: "astra_expedition_set_collision", Destination: &lib.expeditionSetCollision},
		{Name: "astra_expedition_set_safe_zones", Destination: &lib.expeditionSetSafeZones},
		{Name: "astra_expedition_set_encounter_strength", Destination: &lib.expeditionEncounterStrength},
		{Name: "astra_expedition_set_npc_profile", Destination: &lib.expeditionNPCProfile},
		{Name: "astra_expedition_wake_npc", Destination: &lib.expeditionWake},
		{Name: "astra_expedition_sleep_npc", Destination: &lib.expeditionSleep},
		{Name: "astra_expedition_park_npc", Destination: &lib.expeditionPark},
		{Name: "astra_expedition_reset_npc", Destination: &lib.expeditionReset},
		{Name: "astra_expedition_damage_npc", Destination: &lib.expeditionDamage},
		{Name: "astra_step_map_move", Destination: &lib.mapMove},
		{Name: "astra_cylinder_overlaps_box", Destination: &lib.cylinderHit},
		{Name: "astra_cylinder_crosses_region", Destination: &lib.cylinderCross},
		{Name: "astra_octree_create", Destination: &lib.octreeCreate},
		{Name: "astra_octree_destroy", Destination: &lib.octreeDestroy},
		{Name: "astra_octree_query", Destination: &lib.octreeQuery},
		{Name: "astra_expedition_set_player", Destination: &lib.expeditionSetPlayer},
		{Name: "astra_expedition_restore_player", Destination: &lib.expeditionRestorePlayer},
		{Name: "astra_expedition_recover_player", Destination: &lib.expeditionRecoverPlayer},
		{Name: "astra_expedition_read_frame", Destination: &lib.expeditionState},
		{Name: "astra_expedition_step_frame", Destination: &lib.expeditionStep},
	})
	if err != nil {
		return nil, err
	}
	if version := nativeabi.ReadUint32(abi); version != 8 {
		release()
		return nil, fmt.Errorf("Astra simulation ABI %d, expected 8", version)
	}
	if statusID := nativeabi.ReadUint32(attackBuffType); statusID != ArenaAttackBuffStatus {
		release()
		return nil, fmt.Errorf("native attack buff status %d, expected %d", statusID, ArenaAttackBuffStatus)
	}
	return lib, nil
}
