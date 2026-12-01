#!/bin/sh
# Builds the Go core of the app (mobile/setukit) into android/app/libs/setukit.aar.
# Needs the Go version in go.mod, the Android SDK (ANDROID_HOME) and NDK
# (ANDROID_NDK_HOME, or the newest one under $ANDROID_HOME/ndk).
set -eu

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
out="$here/app/libs/setukit.aar"
bin="$here/build/bin"

if [ -z "${ANDROID_NDK_HOME:-}" ] && [ -d "${ANDROID_HOME:-}/ndk" ]; then
  ANDROID_NDK_HOME="$ANDROID_HOME/ndk/$(ls "$ANDROID_HOME/ndk" | sort -V | tail -1)"
  export ANDROID_NDK_HOME
fi

cd "$root/mobile"
# gomobile and gobind at the version pinned in mobile/go.mod.
GOBIN="$bin" go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
PATH="$bin:$PATH"
export PATH

mkdir -p "$(dirname "$out")"
rm -f "$out"
# -androidapi matches minSdk; -trimpath and stripped symbols keep build
# machine paths out of the app.
gomobile bind \
  -target android/arm64,android/arm,android/amd64 \
  -androidapi 30 \
  -trimpath \
  -ldflags "-s -w" \
  -o "$out" \
  ./setukit
rm -f "$here/app/libs/setukit-sources.jar"
echo "built $out"
