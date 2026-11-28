cmake_minimum_required(VERSION 3.28)
project(astra_sim_bridge LANGUAGES CXX)

if(NOT WIN32 OR NOT CMAKE_SIZEOF_VOID_P EQUAL 8)
    message(FATAL_ERROR "The simulation adapter currently targets Windows x64")
endif()

add_subdirectory(../../../../simulation simulation EXCLUDE_FROM_ALL)
add_library(astra_sim_objects OBJECT arena.cpp)
target_compile_features(astra_sim_objects PRIVATE cxx_std_20)
target_compile_definitions(astra_sim_objects PRIVATE ASTRA_SIM_BRIDGE_EXPORTS)
target_link_libraries(astra_sim_objects PUBLIC astra_sim)

add_library(astra_game SHARED)
target_link_libraries(astra_game PRIVATE astra_sim_objects)
