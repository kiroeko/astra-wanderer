cmake_minimum_required(VERSION 3.28)
project(astra_sim_bridge LANGUAGES CXX)

if(NOT (WIN32 OR CMAKE_SYSTEM_NAME STREQUAL "Linux" OR (NOT PROJECT_IS_TOP_LEVEL AND astra_macos_arm64_acceptance_enabled))
        OR NOT CMAKE_SIZEOF_VOID_P EQUAL 8)
    message(FATAL_ERROR "The simulation adapter requires 64-bit Windows or Linux")
endif()

add_subdirectory(../../../../simulation simulation EXCLUDE_FROM_ALL)
add_library(astra_sim_objects OBJECT arena.cpp spatial.cpp)
set_target_properties(astra_sim_objects PROPERTIES POSITION_INDEPENDENT_CODE ON)
target_compile_features(astra_sim_objects PRIVATE cxx_std_20)
target_compile_definitions(astra_sim_objects PRIVATE ASTRA_SIM_BRIDGE_EXPORTS)
target_link_libraries(astra_sim_objects PUBLIC astra_sim)

add_library(astra_game SHARED)
target_link_libraries(astra_game PRIVATE astra_sim_objects)
