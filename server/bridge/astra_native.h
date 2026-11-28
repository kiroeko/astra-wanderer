#pragma once

#include <stdint.h>

#ifdef ASTRA_NATIVE_EXPORTS
#define ASTRA_API __declspec(dllexport)
#else
#define ASTRA_API __declspec(dllimport)
#endif

#ifdef __cplusplus
extern "C" {
#endif

ASTRA_API uint32_t astra_abi_version(void);

typedef struct AstraFighterView {
    int32_t x, z;
    int32_t move_units_per_tick, health, max_health;
    // Remaining simulated ticks of the authored attack increase, zero when absent.
    uint32_t attack_buff_ticks_left;
    uint64_t impact_tick, ready_tick;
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

ASTRA_API void* astra_arena_create(void);
ASTRA_API void* astra_arena_create_at_rate(uint32_t rate);
ASTRA_API void astra_arena_destroy(void* handle);
ASTRA_API int32_t astra_arena_set_player(void* handle, uint32_t seat, uint32_t present);
ASTRA_API int32_t astra_arena_spawn_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile);
ASTRA_API int32_t astra_arena_state(void* handle, AstraArenaFrame* frame);
// The public status type represented by attack_buff_ticks_left in both combat modes.
ASTRA_API uint32_t astra_arena_attack_buff_type(void);
// Command and applied bits are 1 for melee and 2 for the attack buff.
ASTRA_API int32_t astra_arena_step_players(void* handle, const AstraPlayerCommand commands[2],
                                         AstraArenaFrame* frame);

enum { ASTRA_EXPEDITION_PLAYERS = 8, ASTRA_EXPEDITION_NPCS = 12 };
typedef struct AstraExpeditionCommand {
    AstraPlayerCommand input;
    uint32_t target; // Nonzero native NPC code carries a server-validated historical aim.
    int32_t player_view_x, player_view_z, target_view_x, target_view_z;
} AstraExpeditionCommand;

typedef struct AstraExpeditionFrame {
    AstraFighterView players[ASTRA_EXPEDITION_PLAYERS], npcs[ASTRA_EXPEDITION_NPCS];
    uint32_t applied[ASTRA_EXPEDITION_PLAYERS];
    uint32_t event_count;
    AstraCombatEvent events[64];
} AstraExpeditionFrame;

ASTRA_API void* astra_expedition_create(void);
ASTRA_API void* astra_expedition_create_at_rate(uint32_t rate);

typedef struct AstraMapPoint {
    int32_t x, z;
} AstraMapPoint;

typedef struct AstraMapRect {
    AstraMapPoint min, max;
} AstraMapRect;

ASTRA_API void* astra_expedition_create_map(const AstraMapRect* bounds, const AstraMapPoint* camp,
    int32_t detection_range, const AstraMapRect* blockers, uint32_t blocker_count,
    const AstraMapPoint* guards, uint32_t guard_count);
ASTRA_API void* astra_expedition_create_map_at_rate(const AstraMapRect* bounds, const AstraMapPoint* camp,
    int32_t detection_range, const AstraMapRect* blockers, uint32_t blocker_count,
    const AstraMapPoint* guards, uint32_t guard_count, uint32_t rate);
ASTRA_API int32_t astra_step_map_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
    const AstraMapRect* bounds, const AstraMapRect* blockers, uint32_t blocker_count,
    int32_t* next_x, int32_t* next_z);
// An empty profile pointer removes the player.
ASTRA_API int32_t astra_expedition_set_player(void* handle, uint32_t seat, const AstraPlayerProfile* profile);
ASTRA_API int32_t astra_expedition_state(void* handle, AstraExpeditionFrame* frame);
ASTRA_API int32_t astra_expedition_step(void* handle, const AstraExpeditionCommand commands[ASTRA_EXPEDITION_PLAYERS],
                                      AstraExpeditionFrame* frame);
ASTRA_API uint32_t astra_sim_tick_rate(void);
ASTRA_API void astra_step_move(int32_t x, int32_t z, int32_t dx, int32_t dz, int32_t speed,
                              int32_t* next_x, int32_t* next_z);

typedef struct AstraNetEvent {
    uint32_t kind; // 1 connected, 2 disconnected, 3 payload
    uint32_t connection;
    uint32_t size;
    int32_t reason;
} AstraNetEvent;

// Inputs use numeric IPv4:port or [IPv6]:port. Status codes are defined in transport.cpp.
ASTRA_API int32_t astra_net_listen(const char* address, uint32_t capacity, int32_t allow_direct_ip,
                                 void** endpoint, uint16_t* port);
ASTRA_API int32_t astra_net_connect(const char* address, int32_t allow_direct_ip,
                                  void** endpoint, uint32_t* connection);
ASTRA_API int32_t astra_net_connect_authenticated(const char* address, const char* expected_host,
                                                 void** endpoint, uint32_t* connection);
// Certificate requests contain only the native socket's public key.
ASTRA_API int32_t astra_net_certificate_request(void* bytes, uint32_t capacity, uint32_t* size);
ASTRA_API int32_t astra_net_set_certificate(const char* authority, const void* bytes, uint32_t size);
ASTRA_API int32_t astra_net_clear_credentials(void);
ASTRA_API void astra_net_destroy(void* endpoint);
ASTRA_API void astra_net_pump(void);
ASTRA_API int32_t astra_net_read(void* endpoint, AstraNetEvent* event, void* bytes, uint32_t capacity);
// 1 queued, 0 try later or drop, negative connection or input error.
ASTRA_API int32_t astra_net_send(void* endpoint, uint32_t connection, const void* bytes,
                               uint32_t size, int32_t reliable);
ASTRA_API void astra_net_close(void* endpoint, uint32_t connection, int32_t linger);
// Process-wide UDP fault injection for the integration harness. Loss is in basis points.
ASTRA_API int32_t astra_net_test_conditions(uint32_t lag_ms, uint32_t jitter_ms, uint32_t loss);

#ifdef __cplusplus
}
#endif
