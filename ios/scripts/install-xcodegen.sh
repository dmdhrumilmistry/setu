#!/bin/sh
# Builds XcodeGen for CI from one exact commit, whose Package.resolved pins
# its dependencies the same way. `brew install xcodegen` takes whatever is
# newest that day, and this tool writes the project a release is built from.
# On your own Mac, brew is fine.
set -eu

version=2.49.0
commit=45ad520d50c26f42b0f4e823e8dd5e18e3ae27c9
src="${RUNNER_TEMP:?run this in CI}/xcodegen"

git init -q "$src"
git -C "$src" fetch -q --depth 1 https://github.com/yonaskolb/XcodeGen "$commit"
git -C "$src" checkout -q --detach "$commit"
cd "$src"
swift build -c release --only-use-versions-from-resolved-file --product xcodegen
bin="$(swift build -c release --show-bin-path)"
"$bin/xcodegen" --version
echo "installed XcodeGen $version ($commit)"
echo "$bin" >>"$GITHUB_PATH"
