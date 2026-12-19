#!/usr/bin/env bash
# Rebuild vendored browser dependencies. Requires node + npm, curl and unzip.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
cd "$tmp"
npm init -y >/dev/null
npm i --no-audit --no-fund @noble/curves@2.4.0 @xterm/xterm@6.0.0 @xterm/addon-fit@0.11.0 esbuild@0.28.2 >/dev/null
echo "export { schnorr } from '@noble/curves/secp256k1.js';" > entry.js
npx esbuild entry.js --bundle --format=esm --minify --outfile="$here/noble-secp256k1.mjs"
cp node_modules/@xterm/xterm/lib/xterm.mjs node_modules/@xterm/xterm/css/xterm.css "$here/"
cp node_modules/@xterm/addon-fit/lib/addon-fit.mjs "$here/"
sed -i.bak '/sourceMappingURL/d' "$here/xterm.mjs" "$here/addon-fit.mjs" && rm -f "$here"/*.bak
# Nerd Font symbols (powerline arrows, file and git icons in shell prompts),
# a fallback font for the terminals: the release archive is pinned by checksum.
nerd=v3.4.0
nerdsum=8e617904b980fe3648a4b116808788fe50c99d2d495376cb7c0badbd8a564c47
curl -fsSL -o nerd.zip "https://github.com/ryanoasis/nerd-fonts/releases/download/$nerd/NerdFontsSymbolsOnly.zip"
echo "$nerdsum  nerd.zip" | sha256sum -c - >/dev/null
unzip -q -o nerd.zip SymbolsNerdFontMono-Regular.ttf LICENSE -d nerd
cp nerd/SymbolsNerdFontMono-Regular.ttf "$here/"
cp nerd/LICENSE "$here/SymbolsNerdFont-LICENSE"
cd "$here" && sha256sum xterm.mjs xterm.css addon-fit.mjs noble-secp256k1.mjs SymbolsNerdFontMono-Regular.ttf SymbolsNerdFont-LICENSE > SHA256SUMS
echo "vendored files updated; review: git diff -- web/vendor"
