cmake_minimum_required(VERSION 3.28)
project(astra_native LANGUAGES C CXX)

# The shipped client and server load one native library. Each adapter is also buildable
# directly from its own source tree for consumers that need only that ABI.
add_subdirectory(../platform/core/gns/bridge transport EXCLUDE_FROM_ALL)
add_subdirectory(../game/native/bridge game EXCLUDE_FROM_ALL)
add_library(astra_native SHARED)
target_link_libraries(astra_native PRIVATE astra_sim_objects astra_gns_objects)
