#!/usr/bin/env bash
set -euo pipefail

sdk_dir="$(cd "$(dirname "$0")" && pwd)"
output="${1:-"$sdk_dir/library/build/generated/pebble-sync"}"
mkdir -p "$output"
output="$(cd "$output" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

if [[ -z "${ANDROID_HOME:-}" && -z "${ANDROID_SDK_ROOT:-}" && -d "$HOME/Library/Android/sdk" ]]; then
    export ANDROID_HOME="$HOME/Library/Android/sdk"
fi
sdk="${ANDROID_HOME:-${ANDROID_SDK_ROOT:-}}"
if [[ ! -d "$sdk" ]]; then
    echo 'Set ANDROID_HOME to the Android SDK directory.' >&2
    exit 1
fi
export ANDROID_NDK_HOME="${ANDROID_NDK_HOME:-"$sdk/ndk/28.2.13676358"}"
if ! command -v go >/dev/null 2>&1; then
    export PATH="$PATH:/usr/local/go/bin:/opt/homebrew/bin:/usr/local/bin"
fi
if ! command -v go >/dev/null 2>&1; then
    echo 'Install Go and make it available to the Gradle build.' >&2
    exit 1
fi
export GOBIN="$work/bin"
export PATH="$GOBIN:$PATH"
cd "$sdk_dir/native"
go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
gomobile bind -target=android/arm64,android/amd64 -androidapi 26 -javapkg com.pebble.internal \
    -trimpath -tags sqlite_omit_load_extension \
    -ldflags='-s -w -extldflags=-Wl,-z,max-page-size=16384' -o "$work/pebble-sync.aar" .
unzip -q "$work/pebble-sync.aar" 'classes.jar' 'jni/*' -d "$work/aar"
rm -rf "$output/jni"
mv "$work/aar/jni" "$output/jni"
mv "$work/aar/classes.jar" "$output/pebble-sync.jar"
