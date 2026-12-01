#!/bin/sh
# Builds the Go core of the app (mobile/setukit) into
# ios/Frameworks/Setukit.xcframework, for devices and the simulator.
# Needs macOS with Xcode and the Go version in go.mod.
set -eu

here=$(cd "$(dirname "$0")/.." && pwd)
root=$(cd "$here/.." && pwd)
out="$here/Frameworks/Setukit.xcframework"
bin="$here/build/bin"

cd "$root/mobile"
# gomobile and gobind at the version pinned in mobile/go.mod, so the
# bindings match the golang.org/x/mobile/bind the core links.
GOBIN="$bin" go install golang.org/x/mobile/cmd/gomobile golang.org/x/mobile/cmd/gobind
PATH="$bin:$PATH"
export PATH

rm -rf "$out"
mkdir -p "$(dirname "$out")"
# -trimpath and stripped symbols: no build machine paths in the app.
gomobile bind \
  -target ios,iossimulator \
  -iosversion 17.0 \
  -trimpath \
  -ldflags "-s -w" \
  -o "$out" \
  ./setukit
echo "built $out"
