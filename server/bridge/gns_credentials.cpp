#include "steamnetworkingsockets_certstore.h"
#include "clientlib/steamnetworkingsockets_lowlevel.h"

#include <steam/steamnetworkingsockets.h>
#include <ctime>

namespace astra {

void reset_gns_trust() {
    SteamNetworkingSocketsLib::SteamNetworkingGlobalLock lock("AstraResetTrust");
    SteamNetworkingSocketsLib::CertStore_Reset();
}

bool install_gns_certificate(const char* authority, const void* leaf, int size) {
    using namespace SteamNetworkingSocketsLib;
    SteamNetworkingGlobalLock lock("AstraInstallCertificate");
    SteamNetworkingErrMsg error{};
    CMsgSteamDatagramCertificateSigned envelope;
    CMsgSteamDatagramCertificate certificate;
    if (!envelope.ParseFromArray(leaf, size) || envelope.has_private_key_data()
        || !CertStore_AddCertFromBase64(authority, error)) {
        return false;
    }
    const auto* scope = CertStore_CheckCert(envelope, certificate, std::time(nullptr), error);
    return scope && CheckCertAppID(certificate, scope, 0, error)
        && SteamNetworkingSockets()->SetCertificate(leaf, size, error);
}

} // namespace astra
