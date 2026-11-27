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
    uint32_t reserved;
    uint64_t impact_tick, ready_tick;
} AstraFighterView;

typedef struct AstraCombatEvent {
    uint32_t kind, source, target;
    int32_t value;
} AstraCombatEvent;

typedef struct AstraArenaFrame {
    AstraFighterView player, npc;
    uint32_t event_count;
    AstraCombatEvent events[8];
} AstraArenaFrame;

ASTRA_API void* astra_arena_create(void);
ASTRA_API void astra_arena_destroy(void* handle);
ASTRA_API int32_t astra_arena_state(void* handle, AstraArenaFrame* frame);
// Input and return bits: 1 is melee, 2 is the attack buff. Negative means an adapter failure.
ASTRA_API int32_t astra_arena_step(void* handle, int32_t x, int32_t z, uint32_t actions,
                                 AstraArenaFrame* frame);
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
