if(NOT "$ENV{ASTRA_DEP_SOURCE_CACHE}" STREQUAL "")
    set(astra_default_source_cache "$ENV{ASTRA_DEP_SOURCE_CACHE}")
elseif(CMAKE_HOST_WIN32 AND NOT "$ENV{LOCALAPPDATA}" STREQUAL "")
    set(astra_default_source_cache "$ENV{LOCALAPPDATA}/AstraWanderer/dependencies")
else()
    set(astra_default_source_cache "${CMAKE_CURRENT_LIST_DIR}/../../.cache/dependencies")
endif()

set(ASTRA_DEP_SOURCE_CACHE "${astra_default_source_cache}" CACHE PATH
    "Shared cache for third-party source archives and extracted sources")

function(astra_resolve_entt_source output)
    set(entt_revision 85c6bba014049b5de8fad49d25424df2f1f6a8c1) # EnTT v4.0.0
    set(entt_archive_hash 1160aaa50e9f28dc0e250079d6bc507e1566a9ee6db5f4f968a29d357ef17a00)
    cmake_path(ABSOLUTE_PATH ASTRA_DEP_SOURCE_CACHE NORMALIZE OUTPUT_VARIABLE cache_root)
    set(cache_entry "${cache_root}/entt/${entt_revision}")
    set(source_dir "${cache_entry}/source")

    file(MAKE_DIRECTORY "${cache_entry}")
    file(LOCK "${cache_entry}/populate.lock" GUARD FUNCTION TIMEOUT 180)
    if(NOT EXISTS "${source_dir}/CMakeLists.txt")
        set(archive "${cache_entry}/entt.tar.gz")
        set(staging "${cache_entry}/staging")
        message(STATUS "Preparing EnTT v4.0.0 in ${cache_entry}")
        file(DOWNLOAD "https://codeload.github.com/skypjack/entt/tar.gz/${entt_revision}" "${archive}"
            EXPECTED_HASH "SHA256=${entt_archive_hash}"
            TLS_VERIFY ON
            TIMEOUT 120
            INACTIVITY_TIMEOUT 30)
        file(MAKE_DIRECTORY "${staging}")
        file(ARCHIVE_EXTRACT INPUT "${archive}" DESTINATION "${staging}")
        file(RENAME "${staging}/entt-${entt_revision}" "${source_dir}")
    endif()
    set(${output} "${source_dir}" PARENT_SCOPE)
endfunction()

astra_resolve_entt_source(astra_entt_source)
message(STATUS "EnTT source: ${astra_entt_source}")
add_subdirectory("${astra_entt_source}" "${CMAKE_CURRENT_BINARY_DIR}/_deps/entt-build" EXCLUDE_FROM_ALL)
