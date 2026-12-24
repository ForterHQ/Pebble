cmake_minimum_required(VERSION 3.16)
project(pebble_rust LANGUAGES CXX)

if(NOT EXISTS "${PEBBLE_RUST_ARCHIVE}")
    message(FATAL_ERROR "Build the Pebble Rust archive first")
endif()

add_library(pebble_rust SHARED bridge.cpp)
target_compile_features(pebble_rust PRIVATE cxx_std_17)
target_compile_options(pebble_rust PRIVATE -fvisibility=hidden)
target_link_libraries(pebble_rust PRIVATE "${PEBBLE_RUST_ARCHIVE}" ace_napi.z)
target_link_options(pebble_rust PRIVATE -Wl,--gc-sections -Wl,--exclude-libs,ALL)
