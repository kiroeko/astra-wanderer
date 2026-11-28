#include "astra_gns.h"

#include <steam/isteamnetworkingutils.h>
#include <steam/steamnetworkingsockets.h>

#include <algorithm>
#include <cstring>
#include <memory>
#include <mutex>
#include <string>
#include <string_view>
#include <vector>

namespace astra {
void reset_gns_trust();
bool install_gns_certificate(const char* authority, const void* leaf, int size);
}

namespace {

constexpr int max_message_bytes = 64 * 1024;
// Keep local application reasons distinct from GNS transport failures and
// within the range CloseConnection forwards unchanged to the remote peer.
constexpr int end_application_closed = k_ESteamNetConnectionEnd_App_Generic;
constexpr int end_message_too_large = k_ESteamNetConnectionEnd_AppException_Min + 1;
constexpr int end_wrong_identity = k_ESteamNetConnectionEnd_AppException_Min + 2;
constexpr uint32_t max_credential_bytes = 4096;

enum Status : int32_t {
    invalid_argument = -1,
    init_failed = -2,
    socket_failed = -3,
    no_connection = -4,
    credentials_failed = -5,
};

struct Endpoint {
    explicit Endpoint(uint32_t limit) : capacity(limit), events(4 * limit) {
        connections.reserve(limit);
    }

    HSteamListenSocket listener = k_HSteamListenSocket_Invalid;
    HSteamNetPollGroup group = k_HSteamNetPollGroup_Invalid;
    size_t capacity;
    bool direct_ip = true;
    std::string expected_host;
    std::vector<HSteamNetConnection> connections;
    std::vector<AstraNetEvent> events;
    size_t event_head = 0;
    size_t event_count = 0;

    void push(AstraNetEvent event) {
        // Admission leaves room for two transitions per active connection.
        events[(event_head + event_count) % events.size()] = event;
        ++event_count;
    }

    bool pop(AstraNetEvent& event) {
        if (event_count == 0) {
            return false;
        }
        event = events[event_head];
        event_head = (event_head + 1) % events.size();
        --event_count;
        return true;
    }
};

std::mutex runtime_mutex;
std::vector<Endpoint*> endpoints;
bool initialized = false;
std::string trusted_authority;

std::string_view generic_identity(const SteamNetworkingIdentity& identity) {
    const char* name = identity.GetGenericString();
    return name ? name : "";
}

bool local_identity_has_role(std::string_view role) {
    SteamNetworkingIdentity identity;
    return !trusted_authority.empty() && SteamNetworkingSockets()->GetIdentity(&identity)
        && generic_identity(identity).starts_with(role);
}

bool owned(const Endpoint& endpoint, HSteamNetConnection connection) {
    return std::ranges::find(endpoint.connections, connection) != endpoint.connections.end();
}

void close(Endpoint& endpoint, HSteamNetConnection connection, int reason, bool linger) {
    if (std::erase(endpoint.connections, connection) != 0) {
        SteamNetworkingSockets()->CloseConnection(connection, reason, nullptr, linger);
    }
}

void on_connection_changed(SteamNetConnectionStatusChangedCallback_t* event) {
    const auto listener = event->m_info.m_hListenSocket;
    const auto connection = event->m_hConn;
    const auto endpoint = std::ranges::find_if(endpoints, [&](const Endpoint* candidate) {
        if (listener != k_HSteamListenSocket_Invalid) {
            return candidate->listener == listener;
        }
        return candidate->listener == k_HSteamListenSocket_Invalid && owned(*candidate, connection);
    });
    if (endpoint == endpoints.end()) {
        return;
    }

    auto& target = **endpoint;
    auto* sockets = SteamNetworkingSockets();
    switch (event->m_info.m_eState) {
    case k_ESteamNetworkingConnectionState_Connecting:
        if (listener == k_HSteamListenSocket_Invalid) {
            break;
        }
        if (!target.direct_ip && !generic_identity(event->m_info.m_identityRemote).starts_with("astra-c-")) {
            sockets->CloseConnection(connection, end_wrong_identity, nullptr, false);
            break;
        }
        if (target.connections.size() >= target.capacity || target.event_count >= target.capacity * 2 ||
            sockets->AcceptConnection(connection) != k_EResultOK ||
            !sockets->SetConnectionPollGroup(connection, target.group)) {
            sockets->CloseConnection(connection, end_application_closed, nullptr, false);
            break;
        }
        target.connections.push_back(connection);
        break;
    case k_ESteamNetworkingConnectionState_Connected:
        if (owned(target, connection)) {
            if (!target.expected_host.empty() && generic_identity(event->m_info.m_identityRemote) != target.expected_host) {
                target.push({2, connection, 0, end_wrong_identity});
                close(target, connection, end_wrong_identity, false);
            } else {
                target.push({1, connection, 0, 0});
            }
        }
        break;
    case k_ESteamNetworkingConnectionState_ClosedByPeer:
    case k_ESteamNetworkingConnectionState_ProblemDetectedLocally:
        if (owned(target, connection)) {
            target.push({2, connection, 0, event->m_info.m_eEndReason});
            close(target, connection, end_application_closed, false);
        }
        break;
    default:
        break;
    }
}

void socket_options(SteamNetworkingConfigValue_t (&options)[6], int32_t allow_direct_ip) {
    options[0].SetPtr(k_ESteamNetworkingConfig_Callback_ConnectionStatusChanged,
                      reinterpret_cast<void*>(on_connection_changed));
    options[1].SetInt32(k_ESteamNetworkingConfig_IP_AllowWithoutAuth, allow_direct_ip ? 2 : 0);
    options[2].SetInt32(k_ESteamNetworkingConfig_IPLocalHost_AllowWithoutAuth, allow_direct_ip ? 2 : 0);
    options[3].SetInt32(k_ESteamNetworkingConfig_Unencrypted, 0);
    options[4].SetInt32(k_ESteamNetworkingConfig_SendBufferSize, 256 * 1024);
    options[5].SetInt32(k_ESteamNetworkingConfig_TimeoutConnected, 5'000);
}

bool initialize() {
    if (initialized) {
        return true;
    }
    SteamNetworkingErrMsg error{};
    initialized = GameNetworkingSockets_Init(nullptr, error);
    return initialized;
}

void shutdown_runtime() {
    if (initialized) {
        GameNetworkingSockets_Kill();
        astra::reset_gns_trust();
        initialized = false;
        trusted_authority.clear();
    }
}

void release_endpoint(Endpoint& endpoint) {
    auto* sockets = SteamNetworkingSockets();
    while (!endpoint.connections.empty()) {
        close(endpoint, endpoint.connections.back(), end_application_closed, false);
    }
    if (endpoint.listener != k_HSteamListenSocket_Invalid) {
        sockets->CloseListenSocket(endpoint.listener);
    }
    if (endpoint.group != k_HSteamNetPollGroup_Invalid) {
        sockets->DestroyPollGroup(endpoint.group);
    }
    if (endpoints.empty() && trusted_authority.empty()) {
        shutdown_runtime();
    }
}

} // namespace

static_assert(sizeof(AstraNetEvent) == 16);

uint32_t astra_net_abi_version() {
    return 1;
}

int32_t astra_net_certificate_request(void* bytes, uint32_t capacity, uint32_t* size) {
    if (!bytes || !size || capacity == 0 || capacity > max_credential_bytes) {
        return invalid_argument;
    }
    std::lock_guard lock(runtime_mutex);
    if (!initialize()) {
        return init_failed;
    }
    int count = static_cast<int>(capacity);
    SteamNetworkingErrMsg error{};
    if (!SteamNetworkingSockets()->GetCertificateRequest(&count, bytes, error)) {
        return credentials_failed;
    }
    *size = static_cast<uint32_t>(count);
    return 1;
}

int32_t astra_net_set_certificate(const char* authority, const void* bytes, uint32_t size) {
    if (!authority || !bytes || size == 0 || size > max_credential_bytes || std::strlen(authority) > max_credential_bytes) {
        return invalid_argument;
    }
    try {
        std::lock_guard lock(runtime_mutex);
        if (!initialized || (!trusted_authority.empty() && trusted_authority != authority)) {
            return credentials_failed;
        }
        // A failed first attempt must leave no alternative trusted roots.
        if (trusted_authority.empty()) {
            if (!endpoints.empty()) {
                return credentials_failed;
            }
            astra::reset_gns_trust();
        }
        if (!astra::install_gns_certificate(authority, bytes, static_cast<int>(size))) {
            return credentials_failed;
        }
        trusted_authority = authority;
        return 1;
    } catch (...) {
        return credentials_failed;
    }
}

int32_t astra_net_clear_credentials() {
    std::lock_guard lock(runtime_mutex);
    if (!endpoints.empty()) {
        return credentials_failed;
    }
    shutdown_runtime();
    return 1;
}

int32_t astra_net_listen(const char* address, uint32_t capacity, int32_t allow_direct_ip,
                        void** handle, uint16_t* port) {
    SteamNetworkingIPAddr local{};
    if (!address || !handle || !port || capacity == 0 || capacity > 4096 || !local.ParseString(address)) {
        return invalid_argument;
    }
    try {
        std::lock_guard lock(runtime_mutex);
        auto endpoint = std::make_unique<Endpoint>(capacity);
        endpoints.reserve(endpoints.size() + 1);
        if (!initialize()) {
            return init_failed;
        }
        endpoint->direct_ip = allow_direct_ip != 0;
        if (!endpoint->direct_ip && !local_identity_has_role("astra-h-")) {
            return credentials_failed;
        }
        auto* sockets = SteamNetworkingSockets();
        SteamNetworkingConfigValue_t options[6];
        socket_options(options, allow_direct_ip);
        endpoint->group = sockets->CreatePollGroup();
        endpoint->listener = sockets->CreateListenSocketIP(local, static_cast<int>(std::size(options)), options);
        if (endpoint->group == k_HSteamNetPollGroup_Invalid ||
            endpoint->listener == k_HSteamListenSocket_Invalid ||
            !sockets->GetListenSocketAddress(endpoint->listener, &local)) {
            release_endpoint(*endpoint);
            return socket_failed;
        }
        endpoints.push_back(endpoint.get());
        *handle = endpoint.release();
        *port = local.m_port;
        return 1;
    } catch (...) {
        return socket_failed;
    }
}

static int32_t connect_endpoint(const char* address, bool direct_ip, std::string_view expected_host,
                                void** handle, uint32_t* connection) {
    SteamNetworkingIPAddr remote{};
    if (!address || !handle || !connection || !remote.ParseString(address) || remote.m_port == 0) {
        return invalid_argument;
    }
    try {
        std::lock_guard lock(runtime_mutex);
        auto endpoint = std::make_unique<Endpoint>(1);
        endpoints.reserve(endpoints.size() + 1);
        if (!initialize()) {
            return init_failed;
        }
        endpoint->direct_ip = direct_ip;
        endpoint->expected_host = expected_host;
        if (!direct_ip && !local_identity_has_role("astra-c-")) {
            return credentials_failed;
        }
        auto* sockets = SteamNetworkingSockets();
        SteamNetworkingConfigValue_t options[6];
        socket_options(options, direct_ip);
        endpoint->group = sockets->CreatePollGroup();
        const auto peer = sockets->ConnectByIPAddress(remote, static_cast<int>(std::size(options)), options);
        if (peer != k_HSteamNetConnection_Invalid) {
            endpoint->connections.push_back(peer);
        }
        if (endpoint->group == k_HSteamNetPollGroup_Invalid || peer == k_HSteamNetConnection_Invalid ||
            !sockets->SetConnectionPollGroup(peer, endpoint->group)) {
            release_endpoint(*endpoint);
            return socket_failed;
        }
        endpoints.push_back(endpoint.get());
        *connection = peer;
        *handle = endpoint.release();
        return 1;
    } catch (...) {
        return socket_failed;
    }
}

int32_t astra_net_connect(const char* address, int32_t allow_direct_ip, void** handle,
                         uint32_t* connection) {
    return connect_endpoint(address, allow_direct_ip != 0, {}, handle, connection);
}

int32_t astra_net_connect_authenticated(const char* address, const char* expected_host, void** handle,
                                       uint32_t* connection) {
    if (!expected_host || !std::string_view(expected_host).starts_with("astra-h-")
        || std::strlen(expected_host) >= SteamNetworkingIdentity::k_cchMaxGenericString) {
        return invalid_argument;
    }
    return connect_endpoint(address, false, expected_host, handle, connection);
}

void astra_net_destroy(void* handle) {
    if (!handle) {
        return;
    }
    std::lock_guard lock(runtime_mutex);
    std::unique_ptr<Endpoint> endpoint(static_cast<Endpoint*>(handle));
    std::erase(endpoints, endpoint.get());
    release_endpoint(*endpoint);
}

void astra_net_pump() {
    std::lock_guard lock(runtime_mutex);
    if (!endpoints.empty()) {
        SteamNetworkingSockets()->RunCallbacks();
    }
}

int32_t astra_net_read(void* handle, AstraNetEvent* event, void* bytes, uint32_t capacity) {
    if (!handle || !event || !bytes) {
        return invalid_argument;
    }
    std::lock_guard lock(runtime_mutex);
    auto& endpoint = *static_cast<Endpoint*>(handle);
    if (endpoint.pop(*event)) {
        return 1;
    }
    SteamNetworkingMessage_t* message = nullptr;
    const auto result = SteamNetworkingSockets()->ReceiveMessagesOnPollGroup(endpoint.group, &message, 1);
    if (result <= 0) {
        return result == 0 ? 0 : socket_failed;
    }
    // A queued packet can outlive the transport connection that sent it.
    if (!owned(endpoint, message->m_conn)) {
        message->Release();
        return 0;
    }
    if (message->m_cbSize <= 0 || static_cast<uint32_t>(message->m_cbSize) > capacity) {
        *event = {2, message->m_conn, 0, end_message_too_large};
        close(endpoint, message->m_conn, end_message_too_large, false);
    } else {
        const auto size = static_cast<uint32_t>(message->m_cbSize);
        const auto unreliable = (message->m_nFlags & k_nSteamNetworkingSend_Reliable) == 0 ? 1 : 0;
        *event = {3, message->m_conn, size, unreliable};
        std::memcpy(bytes, message->m_pData, size);
    }
    message->Release();
    return 1;
}

int32_t astra_net_send(void* handle, uint32_t connection, const void* bytes, uint32_t size,
                      int32_t reliable) {
    if (!handle || !bytes || size == 0 || size > max_message_bytes) {
        return invalid_argument;
    }
    std::lock_guard lock(runtime_mutex);
    if (!owned(*static_cast<Endpoint*>(handle), connection)) {
        return no_connection;
    }
    const int flags = reliable ? k_nSteamNetworkingSend_ReliableNoNagle : k_nSteamNetworkingSend_UnreliableNoDelay;
    const auto status = SteamNetworkingSockets()->SendMessageToConnection(connection, bytes, size, flags, nullptr);
    switch (status) {
    case k_EResultOK: return 1;
    case k_EResultLimitExceeded:
    case k_EResultIgnored: return 0;
    default: return no_connection;
    }
}

void astra_net_close(void* handle, uint32_t connection, int32_t linger) {
    if (handle) {
        std::lock_guard lock(runtime_mutex);
        close(*static_cast<Endpoint*>(handle), connection, end_application_closed, linger != 0);
    }
}

int32_t astra_net_test_conditions(uint32_t lag_ms, uint32_t jitter_ms, uint32_t loss) {
    if (lag_ms > 1'000 || jitter_ms > 1'000 || loss > 10'000) {
        return invalid_argument;
    }
    std::lock_guard lock(runtime_mutex);
    auto* utils = SteamNetworkingUtils();
    const bool ok = utils->SetGlobalConfigValueInt32(k_ESteamNetworkingConfig_FakePacketLag_Send, lag_ms)
        && utils->SetGlobalConfigValueFloat(k_ESteamNetworkingConfig_FakePacketLoss_Send, loss / 100.0F)
        && utils->SetGlobalConfigValueFloat(k_ESteamNetworkingConfig_FakePacketJitter_Send_Avg, jitter_ms / 2.0F)
        && utils->SetGlobalConfigValueFloat(k_ESteamNetworkingConfig_FakePacketJitter_Send_Max, static_cast<float>(jitter_ms))
        && utils->SetGlobalConfigValueFloat(k_ESteamNetworkingConfig_FakePacketJitter_Send_Pct, jitter_ms > 0 ? 100.0F : 0.0F);
    return ok ? 1 : socket_failed;
}
