#!/usr/bin/env bash
set -euo pipefail

platform=${1:?Usage: build-native.sh apple|android|harmony OUTPUT}
output=${2:?Choose an output directory}
mkdir -p "$output"
output=$(cd "$output" && pwd)
root=$(cd "$(dirname "$0")" && pwd)
export CARGO_TARGET_DIR=${CARGO_TARGET_DIR:-"$root/target"}
manifest="$root/Cargo.toml"
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT

generate() {
    local language=$1 library
    case "$(uname -s)" in
        Darwin) library=libpebble_core_bridge.dylib ;;
        Linux) library=libpebble_core_bridge.so ;;
        *) echo 'UniFFI generation requires a macOS or Linux host.' >&2; return 1 ;;
    esac
    cargo build --locked --manifest-path "$manifest" -p pebble-bindings --lib
    (cd "$root" && cargo run --locked --manifest-path "$manifest" -p pebble-bindings --features bindgen --bin pebble-bindgen -- \
        generate --library "$CARGO_TARGET_DIR/debug/$library" --language "$language" \
        --config "$root/bindings/uniffi.toml" --out-dir "$build/bindings" --no-format --metadata-no-deps)
}

case "$platform" in
    apple)
        export MACOSX_DEPLOYMENT_TARGET=14.0 IPHONEOS_DEPLOYMENT_TARGET=17.0

        generate swift
        mkdir -p "$build/headers"
        cp "$build/bindings/PebbleCore.h" "$build/headers/"
        cp "$build/bindings/PebbleCore.modulemap" "$build/headers/module.modulemap"
        macos=()
        simulator=()
        device=()
        for target in ${PEBBLE_APPLE_TARGETS:-aarch64-apple-darwin x86_64-apple-darwin aarch64-apple-ios aarch64-apple-ios-sim x86_64-apple-ios}; do
            cargo build --locked --manifest-path "$manifest" -p pebble-bindings --release --lib --target "$target"
            archive="$CARGO_TARGET_DIR/$target/release/libpebble_core_bridge.a"
            case "$target" in
                *-apple-darwin) macos+=("$archive") ;;
                aarch64-apple-ios) device+=("$archive") ;;
                aarch64-apple-ios-sim|x86_64-apple-ios) simulator+=("$archive") ;;
                *) echo "Unsupported Apple target: $target" >&2; exit 1 ;;
            esac
        done
        apple_args=()
        add_slice() {
            local platform=$1
            shift
            if [[ "$#" -gt 0 ]]; then
                mkdir -p "$build/$platform"
                local archive="$build/$platform/libpebble_core_bridge.a"
                xcrun lipo -create "$@" -output "$archive"
                apple_args+=(-library "$archive" -headers "$build/headers")
            fi
        }
        add_slice macos "${macos[@]}"
        add_slice ios "${device[@]}"
        add_slice simulator "${simulator[@]}"
        xcodebuild -create-xcframework "${apple_args[@]}" -output "$build/PebbleCore.xcframework"
        mkdir -p "$output/Sources/PebbleBindings/Generated" "$output/Frameworks"
        rm -rf "$output/Frameworks/PebbleCore.xcframework"
        mv "$build/PebbleCore.xcframework" "$output/Frameworks/"
        cp "$build/bindings/PebbleBindings.swift" "$output/Sources/PebbleBindings/Generated/"
        ;;
    android)
        generate kotlin
        sdk=${ANDROID_HOME:-${ANDROID_SDK_ROOT:-"$HOME/Library/Android/sdk"}}
        ndk=${ANDROID_NDK_HOME:-"$sdk/ndk/28.2.13676358"}
        case "$(uname -s)" in
            Darwin) host=darwin-x86_64 ;;
            Linux) host=linux-x86_64 ;;
            *) echo 'Android compilation requires a macOS or Linux host.' >&2; exit 1 ;;
        esac
        tools="$ndk/toolchains/llvm/prebuilt/$host/bin"
        for entry in aarch64-linux-android:arm64-v8a x86_64-linux-android:x86_64; do
            target=${entry%:*}
            abi=${entry#*:}
            compiler="$tools/${target}26-clang"
            if [[ ! -x "$compiler" ]]; then
                echo "Android NDK compiler not found: $compiler" >&2
                exit 1
            fi
            lower=${target//-/_}
            upper=$(printf '%s' "$lower" | tr '[:lower:]' '[:upper:]')
            env "CC_$lower=$compiler" "AR_$lower=$tools/llvm-ar" \
                "CARGO_TARGET_${upper}_LINKER=$compiler" \
                "CARGO_TARGET_${upper}_RUSTFLAGS=-C link-arg=-Wl,-z,max-page-size=16384" \
                cargo build --locked --manifest-path "$manifest" -p pebble-bindings --release --lib --target "$target"
            mkdir -p "$output/jni/$abi"
            cp "$CARGO_TARGET_DIR/$target/release/libpebble_core_bridge.so" "$output/jni/$abi/"
        done
        mkdir -p "$output/kotlin"
        cp -R "$build/bindings/." "$output/kotlin/"
        ;;
    harmony)
        ohos=${OHOS_NDK_HOME:?"Set OHOS_NDK_HOME to the OpenHarmony native SDK"}
        compiler="$ohos/llvm/bin/aarch64-unknown-linux-ohos-clang"
        if [[ ! -x "$compiler" ]]; then
            echo "Harmony NDK compiler not found: $compiler" >&2
            exit 1
        fi
        env "CC_aarch64_unknown_linux_ohos=$compiler" "AR_aarch64_unknown_linux_ohos=$ohos/llvm/bin/llvm-ar" \
            "CARGO_TARGET_AARCH64_UNKNOWN_LINUX_OHOS_LINKER=$compiler" \
            cargo build --locked --manifest-path "$manifest" -p pebble-bindings --release --lib \
                --no-default-features --features harmony --target aarch64-unknown-linux-ohos
        cmake -S "$root/../harmony/native" -B "$build/ohos" \
            -DCMAKE_TOOLCHAIN_FILE="$ohos/build/cmake/ohos.toolchain.cmake" -DOHOS_ARCH=arm64-v8a -DOHOS_STL=c++_static \
            -DCMAKE_BUILD_TYPE=Release \
            -DPEBBLE_RUST_ARCHIVE="$CARGO_TARGET_DIR/aarch64-unknown-linux-ohos/release/libpebble_core_bridge.a"
        cmake --build "$build/ohos" --parallel
        cp "$build/ohos/libpebble_rust.so" "$output/"
        ;;
    *)
        echo "Unsupported platform: $platform" >&2
        exit 1
        ;;
esac
