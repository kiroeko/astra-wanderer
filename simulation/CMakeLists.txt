cmake_minimum_required(VERSION 3.28)

project(astra_sim LANGUAGES CXX)

set(CMAKE_CXX_STANDARD 20)
set(CMAKE_CXX_STANDARD_REQUIRED ON)
set(CMAKE_CXX_EXTENSIONS OFF)

include(cmake/EnTT.cmake)

add_library(astra_sim STATIC
    src/actors.cpp
    src/arena.cpp
    src/attributes.cpp
    src/behavior_tree.cpp
    src/behavior_tree_data.cpp
    src/buffs.cpp
    src/octree.cpp
    src/spatial.cpp
)
target_include_directories(astra_sim PUBLIC include)
target_compile_features(astra_sim PUBLIC cxx_std_20)
target_link_libraries(astra_sim PRIVATE EnTT::EnTT)
set_target_properties(astra_sim PROPERTIES POSITION_INDEPENDENT_CODE ON)

if(PROJECT_IS_TOP_LEVEL)
    include(CTest)
    if(BUILD_TESTING)
        add_executable(astra_sim_tests tests/arena_tests.cpp)
        target_link_libraries(astra_sim_tests PRIVATE astra_sim)
        add_test(NAME astra_sim_arena COMMAND astra_sim_tests)

        foreach(suite IN ITEMS actors buffs behavior_tree spatial)
            add_executable(astra_sim_${suite}_tests tests/${suite}_tests.cpp)
            target_link_libraries(astra_sim_${suite}_tests PRIVATE astra_sim)
            add_test(NAME astra_sim_${suite} COMMAND astra_sim_${suite}_tests)
        endforeach()
    endif()
endif()
