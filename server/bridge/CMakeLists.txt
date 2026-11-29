cmake_minimum_required(VERSION 3.28)
project(astra_native LANGUAGES C CXX)

option(ASTRA_MACOS_ARM64_ACCEPTANCE "Build the combined macOS arm64 client acceptance bridge" OFF)
set(astra_macos_arm64_acceptance_enabled FALSE)
if(ASTRA_MACOS_ARM64_ACCEPTANCE)
    set(acceptance_arch "${CMAKE_SYSTEM_PROCESSOR}")
    if(CMAKE_OSX_ARCHITECTURES)
        set(acceptance_arch "${CMAKE_OSX_ARCHITECTURES}")
    endif()
    if(NOT CMAKE_SYSTEM_NAME STREQUAL "Darwin" OR NOT acceptance_arch STREQUAL "arm64" OR NOT CMAKE_SIZEOF_VOID_P EQUAL 8)
        message(FATAL_ERROR "ASTRA_MACOS_ARM64_ACCEPTANCE requires a macOS arm64 target")
    endif()
    set(astra_macos_arm64_acceptance_enabled TRUE)
endif()

# The shipped client and server load one native library. Each adapter is also buildable
# directly from its own source tree for consumers that need only that ABI.
add_subdirectory(../platform/core/gns/bridge transport EXCLUDE_FROM_ALL)
add_subdirectory(../game/native/bridge game EXCLUDE_FROM_ALL)
add_library(astra_native SHARED)
target_link_libraries(astra_native PRIVATE astra_sim_objects astra_gns_objects)
