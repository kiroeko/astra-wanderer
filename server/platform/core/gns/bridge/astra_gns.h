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
ASTRA_GNS_API void astra_net_close(void* endpoint, uint32_t connection, int32_t linger);
// Process-wide UDP fault injection for the integration harness. Loss is in basis points.
ASTRA_GNS_API int32_t astra_net_test_conditions(uint32_t lag_ms, uint32_t jitter_ms, uint32_t loss);

#ifdef __cplusplus
}
#endif
