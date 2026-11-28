# The upstream open-source listener assumes that it has no certificate
# authority. Leave its strict handshake intact and allow an installed signed
# certificate at listener creation. Compile a copy so the checkout stays clean.
set(gns_udp_dir "${ASTRA_GNS_SOURCE}/src/steamnetworkingsockets/clientlib")
set(gns_udp_source "${gns_udp_dir}/steamnetworkingsockets_udp.cpp")
set_property(DIRECTORY APPEND PROPERTY CMAKE_CONFIGURE_DEPENDS "${gns_udp_source}")
file(READ "${gns_udp_source}" gns_udp_content)
set(gns_listener_guard "if ( IP_AllowWithoutAuth == 0 )")
string(FIND "${gns_udp_content}" "${gns_listener_guard}" gns_listener_guard_offset)
if(gns_listener_guard_offset EQUAL -1)
    message(FATAL_ERROR "Review the GNS strict listener guard when changing the pinned GNS revision")
endif()
string(REPLACE "${gns_listener_guard}"
    "if ( IP_AllowWithoutAuth == 0 && !m_pSteamNetworkingSocketsInterface->m_msgSignedCert.has_ca_signature() )"
    gns_udp_content "${gns_udp_content}")
set(patched_gns_udp "${CMAKE_CURRENT_BINARY_DIR}/gns_udp_with_local_authority.cpp")
file(GENERATE OUTPUT "${patched_gns_udp}" CONTENT "${gns_udp_content}")
set_source_files_properties("${patched_gns_udp}" TARGET_DIRECTORY GameNetworkingSockets_s PROPERTIES GENERATED TRUE)
set_source_files_properties("${gns_udp_source}" TARGET_DIRECTORY GameNetworkingSockets_s PROPERTIES HEADER_FILE_ONLY TRUE)
target_sources(GameNetworkingSockets_s PRIVATE "${patched_gns_udp}" "${CMAKE_CURRENT_SOURCE_DIR}/gns_credentials.cpp")
target_include_directories(GameNetworkingSockets_s PRIVATE
    "${ASTRA_GNS_SOURCE}/src/steamnetworkingsockets" "${gns_udp_dir}")
