#pragma once

#include <stdint.h>

#if !defined(_WIN32)
#define ASTRA_SIM_API __attribute__((visibility("default")))
#elif defined(ASTRA_SIM_BRIDGE_EXPORTS)
#define ASTRA_SIM_API __declspec(dllexport)
#else
#define ASTRA_SIM_API __declspec(dllimport)
#endif

#ifdef __cplusplus
extern "C" {
#endif

ASTRA_SIM_API uint32_t astra_sim_abi_version(void);

typedef struct AstraSpatialPoint {
    int32_t x, y, z;
} AstraSpatialPoint;

typedef struct AstraSpatialBox {
    AstraSpatialPoint min, max;
} AstraSpatialBox;

typedef struct AstraOctreeEntry {
    AstraSpatialBox bounds;
    uint32_t id;
} AstraOctreeEntry;

ASTRA_SIM_API void* astra_octree_create(const AstraSpatialBox* bounds, const AstraOctreeEntry* entries, uint32_t count);
ASTRA_SIM_API void astra_octree_destroy(void* tree);
ASTRA_SIM_API uint32_t astra_octree_query(const void* tree, const AstraSpatialBox* bounds, uint32_t* ids, uint32_t capacity);

ASTRA_SIM_API uint32_t astra_cylinder_overlaps_box(const AstraSpatialPoint* feet,
    int32_t radius, int32_t height, const AstraSpatialBox* box);
ASTRA_SIM_API uint32_t astra_cylinder_crosses_region(const AstraSpatialPoint* from, const AstraSpatialPoint* to,
    int32_t radius, int32_t height, const AstraSpatialBox* box);

typedef struct AstraFighterView {
    int32_t x, z;
    int32_t move_units_per_tick, health, max_health;
    // Remaining simulated ticks of the authored attack increase, zero when absent.
    uint32_t attack_buff_ticks_left;
    uint64_t impact_tick, ready_tick;
    int32_t attack_damage, attack_range;
    uint32_t attack_windup_ticks;
    uint32_t focus_target_plus_one;
} AstraFighterView;

typedef struct AstraCombatEvent {
    uint32_t kind, source, target;
    int32_t value;
} AstraCombatEvent;

typedef struct AstraPlayerCommand {
    int32_t x, z;
    uint32_t actions;
} AstraPlayerCommand;

enum AstraPlayerProfileFields {
    ASTRA_PROFILE_POSITION = 1 << 0,
    ASTRA_PROFILE_MAX_HEALTH = 1 << 1,
    ASTRA_PROFILE_SPEED = 1 << 2,
    ASTRA_PROFILE_DAMAGE = 1 << 3,
    ASTRA_PROFILE_RANGE = 1 << 4,
};

typedef struct AstraPlayerProfile {
    uint32_t fields;
    int32_t x, z;
    int32_t max_health, move_units_per_tick, attack_damage, attack_range;
} AstraPlayerProfile;

typedef struct AstraArenaFrame {
    AstraFighterView players[2], npc;
    uint32_t applied[2];
    uint32_t event_count;
    AstraCombatEvent events[12];
} AstraArenaFrame;

ASTRA_SIM_API void* astra_arena_create(void);
ASTRA_SIM_API void* astra_arena_create_at_rate(uint32_t rate);
ASTRA_SIM_API void astra_arena_destroy(void* handle);
ASTRA_SIM_API int32_t astra_arena_set_player(void* handle, uint32_t seat, uint32_t present);
ASTRA_SIM_API int32_t astra_arena_spawn_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile);
ASTRA_SIM_API int32_t astra_arena_state(void* handle, AstraArenaFrame* frame);
// The public status type represented by attack_buff_ticks_left in both combat modes.
ASTRA_SIM_API uint32_t astra_arena_attack_buff_type(void);
// Command and applied bits are 1 for melee and 2 for the attack buff.
ASTRA_SIM_API int32_t astra_arena_step_players(void* handle, const AstraPlayerCommand commands[2],
                                         AstraArenaFrame* frame);

// A null destination queries the required length. The return value is the byte
// count, -2 when the image or destination is over budget, or -1 on other failure.
ASTRA_SIM_API int32_t astra_combat_save(void* handle, uint8_t* data, uint32_t capacity);
ASTRA_SIM_API int32_t astra_combat_restore(void* handle, const uint8_t* data, uint32_t length);

enum AstraAttributeKind {
    ASTRA_ATTRIBUTE_ABSENT = 0,
    ASTRA_ATTRIBUTE_BOOL = 1,
    ASTRA_ATTRIBUTE_INTEGER = 2,
    ASTRA_ATTRIBUTE_DECIMAL = 3,
    ASTRA_ATTRIBUTE_STRING = 4,
};

typedef struct AstraAttributeName {
    uint8_t bytes[32];
} AstraAttributeName;

typedef struct AstraAttributeValue {
    uint32_t kind;
    int32_t value; // Booleans are 0/1. Decimals are signed thousandths.
    uint32_t length;
    uint8_t text[1024];
} AstraAttributeValue;

// Read only the named effective attributes for one active player. No buffers
// are retained. Unknown or unowned attributes return ASTRA_ATTRIBUTE_ABSENT.
ASTRA_SIM_API int32_t astra_combat_read_attributes(void* handle, uint32_t seat,
    const AstraAttributeName* names, AstraAttributeValue* values, uint32_t count);

typedef struct AstraExpeditionCommand {
    AstraPlayerCommand input;
    uint32_t target; // Nonzero native NPC code carries a server-validated historical aim.
    int32_t player_view_x, player_view_z, target_view_x, target_view_z;
    uint32_t move_percent;
    int32_t attack_bonus, defense_bonus;
} AstraExpeditionCommand;

typedef struct AstraExpeditionFrame {
    uint32_t npc_count, npc_steps, event_count;
} AstraExpeditionFrame;

typedef struct AstraExpeditionNPC {
    uint32_t code;
    uint32_t encounter_level;
    AstraFighterView fighter;
} AstraExpeditionNPC;

typedef struct AstraMapPoint {
    int32_t x, z;
} AstraMapPoint;

typedef struct AstraMapRect {
    AstraMapPoint min, max;
} AstraMapRect;

typedef struct AstraSafeZone {
    AstraMapPoint center;
    int32_t radius;
} AstraSafeZone;

ASTRA_SIM_API void* astra_expedition_create(const AstraMapRect* bounds, const AstraMapPoint* camp,
    int32_t detection_range, uint32_t rate, uint32_t player_count);
ASTRA_SIM_API int32_t astra_expedition_set_collision(void* handle, const AstraMapRect* blockers, uint32_t count, int32_t cell_size);
ASTRA_SIM_API int32_t astra_expedition_set_safe_zones(void* handle, const AstraSafeZone* zones, uint32_t count);
ASTRA_SIM_API int32_t astra_expedition_set_encounter_strength(void* handle, uint32_t world_level, uint32_t health_percent, uint32_t damage_percent);
ASTRA_SIM_API int32_t astra_expedition_wake_npc(void* handle, uint32_t code, int32_t x, int32_t z);
ASTRA_SIM_API int32_t astra_expedition_set_npc_profile(void* handle, uint32_t code, const AstraPlayerProfile* profile);
// A return value of 1 defers sleep until an in-flight combat action finishes.
ASTRA_SIM_API int32_t astra_expedition_sleep_npc(void* handle, uint32_t code);
ASTRA_SIM_API int32_t astra_expedition_park_npc(void* handle, uint32_t code);
// Discard a defeated NPC. Zero keeps its active slot; one releases it or discards dormant state.
ASTRA_SIM_API int32_t astra_expedition_reset_npc(void* handle, uint32_t code, int32_t x, int32_t z, uint32_t keep_awake);
// Apply damage after the melee step. Returns remaining health, -2 for a rejected hit, or -1 for an error.
ASTRA_SIM_API int32_t astra_expedition_damage_npc(void* handle, uint32_t source, uint32_t target, int32_t damage);
ASTRA_SIM_API int32_t astra_step_map_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
    const AstraMapRect* bounds, const AstraMapRect* blockers, uint32_t blocker_count,
    int32_t* next_x, int32_t* next_z);
// An empty profile pointer removes the player.
ASTRA_SIM_API int32_t astra_expedition_set_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile);
ASTRA_SIM_API int32_t astra_expedition_restore_player(void* handle, uint32_t seat, int32_t health, uint64_t melee_wait);
ASTRA_SIM_API int32_t astra_expedition_recover_player(void* handle, uint32_t seat, int32_t amount);
// Commands, players and applied must each have the player_count used to create the room.
ASTRA_SIM_API int32_t astra_expedition_read_frame(void* handle, AstraExpeditionFrame* frame,
    AstraFighterView* players, uint32_t* applied, uint32_t player_count, AstraExpeditionNPC* npcs, uint32_t npc_capacity,
    AstraCombatEvent* events, uint32_t event_capacity);
ASTRA_SIM_API int32_t astra_expedition_step_frame(void* handle, const AstraExpeditionCommand* commands,
    AstraExpeditionFrame* frame, AstraFighterView* players, uint32_t* applied, uint32_t player_count,
    AstraExpeditionNPC* npcs, uint32_t npc_capacity, AstraCombatEvent* events, uint32_t event_capacity);
ASTRA_SIM_API uint32_t astra_sim_tick_rate(void);
ASTRA_SIM_API void astra_step_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                              int32_t* next_x, int32_t* next_z);

#ifdef __cplusplus
}
#endif
