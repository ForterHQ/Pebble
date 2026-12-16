#!/bin/sh
set -eu

sdk_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo=$(CDPATH= cd -- "$sdk_dir/../.." && pwd)
build=$(mktemp -d)
trap 'rm -rf "$build"' EXIT HUP INT TERM

build_slice() {
    platform=$1
    sdk=$2
    goos=$3
    arch=$4
    target=$5
    dir="$build/$platform-$arch"
    mkdir -p "$dir/headers"
    sdkroot=$(xcrun --sdk "$sdk" --show-sdk-path)
    clang=$(xcrun --sdk "$sdk" --find clang)
    (
        cd "$repo"
        # GRDB uses Apple's SQLite. Both clients must link to that same library.
        CGO_ENABLED=1 GOOS="$goos" GOARCH="$arch" CC="$clang -target $target -isysroot $sdkroot" \
            CGO_CFLAGS="-I$sdkroot/usr/include" CGO_LDFLAGS="-L$sdkroot/usr/lib" \
            go build -tags 'libsqlite3 sqlite_omit_load_extension' -trimpath -buildmode=c-archive \
                -o "$dir/libPebbleSync.a" ./sdk/ios/native
    )
}

prepare_headers() {
    cp "$1/libPebbleSync.h" "$2/headers/PebbleSync.h"
    cat > "$2/headers/module.modulemap" <<'MAP'
module PebbleSync {
    header "PebbleSync.h"
    export *
}
MAP
}

build_slice macos macosx darwin arm64 arm64-apple-macos14.0
build_slice macos macosx darwin amd64 x86_64-apple-macos14.0
build_slice ios iphoneos ios arm64 arm64-apple-ios17.0
build_slice simulator iphonesimulator ios arm64 arm64-apple-ios17.0-simulator
build_slice simulator iphonesimulator ios amd64 x86_64-apple-ios17.0-simulator

for platform in macos simulator; do
    mkdir -p "$build/$platform/headers"
    xcrun lipo -create "$build/$platform-arm64/libPebbleSync.a" "$build/$platform-amd64/libPebbleSync.a" \
        -output "$build/$platform/libPebbleSync.a"
    prepare_headers "$build/$platform-arm64" "$build/$platform"
done
prepare_headers "$build/ios-arm64" "$build/ios-arm64"

xcodebuild -create-xcframework \
    -library "$build/macos/libPebbleSync.a" -headers "$build/macos/headers" \
    -library "$build/ios-arm64/libPebbleSync.a" -headers "$build/ios-arm64/headers" \
    -library "$build/simulator/libPebbleSync.a" -headers "$build/simulator/headers" \
    -output "$build/PebbleSync.xcframework"
destination="$sdk_dir/Frameworks/PebbleSync.xcframework"
rm -rf "$destination"
mv "$build/PebbleSync.xcframework" "$destination"
