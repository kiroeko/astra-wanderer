#pragma once

#include <stdint.h>

#if !defined(_WIN32)
#define ASTRA_GNS_API __attribute__((visibility("default")))
#elif defined(ASTRA_GNS_EXPORTS)
#define ASTRA_GNS_API __declspec(dllexport)
#else
#define ASTRA_GNS_API __declspec(dllimport)
#endif

#ifdef __cplusplus
extern "C" {
#endif

ASTRA_GNS_API uint32_t astra_net_abi_version(void);

typedef struct AstraNetEvent {
    uint32_t kind; // 1 connected, 2 disconnected, 3 payload
    uint32_t connection;
    uint32_t size;
    int32_t detail; // Disconnect reason, or 1 for an unreliable payload.
} AstraNetEvent;

enum { ASTRA_NET_LANE_COUNT = 2 };

typedef struct AstraNetLaneStatus {
    int32_t pending_reliable;
    int32_t pending_unreliable;
    int32_t sent_unacked_reliable;
    int32_t reserved;
    int64_t queue_time_usec;
} AstraNetLaneStatus;

// Inputs use numeric IPv4:port or [IPv6]:port. Status codes are defined in transport.cpp.
ASTRA_GNS_API int32_t astra_net_listen(const char* address, uint32_t capacity, int32_t allow_direct_ip,
                                 void** endpoint, uint16_t* port);
ASTRA_GNS_API int32_t astra_net_connect(const char* address, int32_t allow_direct_ip,
                                  void** endpoint, uint32_t* connection);
ASTRA_GNS_API int32_t astra_net_connect_authenticated(const char* address, const char* expected_host,
                                                 void** endpoint, uint32_t* connection);
// Certificate requests contain only the native socket's public key.
ASTRA_GNS_API int32_t astra_net_certificate_request(void* bytes, uint32_t capacity, uint32_t* size);
ASTRA_GNS_API int32_t astra_net_set_certificate(const char* authority, const void* bytes, uint32_t size);
ASTRA_GNS_API int32_t astra_net_clear_credentials(void);
ASTRA_GNS_API void astra_net_destroy(void* endpoint);
ASTRA_GNS_API void astra_net_pump(void);
ASTRA_GNS_API int32_t astra_net_read(void* endpoint, AstraNetEvent* event, void* bytes, uint32_t capacity);
// 1 queued, 0 try later or drop, negative connection or input error.
ASTRA_GNS_API int32_t astra_net_send(void* endpoint, uint32_t connection, const void* bytes,
                               uint32_t size, int32_t reliable);
// Configure the connection's two outbound lanes. Control and state share
// bandwidth with relative weights of 4 and 1 when both have queued data.
ASTRA_GNS_API int32_t astra_net_configure_lanes(void* endpoint, uint32_t connection);
ASTRA_GNS_API int32_t astra_net_send_lane(void* endpoint, uint32_t connection, const void* bytes,
                                        uint32_t size, int32_t reliable, uint8_t lane);
// 1 sampled, 0 connection has no available two-lane sample, negative input/transport error.
ASTRA_GNS_API int32_t astra_net_lane_status(void* endpoint, uint32_t connection,
                                          AstraNetLaneStatus lanes[ASTRA_NET_LANE_COUNT]);
ASTRA_GNS_API void astra_net_close(void* endpoint, uint32_t connection, int32_t linger);
// Process-wide UDP fault injection for the integration harness. Loss is in basis points.
ASTRA_GNS_API int32_t astra_net_test_conditions(uint32_t lag_ms, uint32_t jitter_ms, uint32_t loss);

#ifdef __cplusplus
}
#endif
