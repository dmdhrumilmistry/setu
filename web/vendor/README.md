# Vendored browser dependencies

These files are committed so the static page never loads third-party code at
runtime (no CDN = no CDN compromise). Regenerate with `web/vendor/update.sh`
and review the diff + `SHA256SUMS` before committing.

| File | Source |
| --- | --- |
| `xterm.mjs`, `xterm.css` | `@xterm/xterm@6.0.0` |
| `addon-fit.mjs` | `@xterm/addon-fit@0.11.0` |
| `noble-secp256k1.mjs` | `@noble/curves@2.4.0` (`schnorr` export only, bundled with esbuild) |
| `SymbolsNerdFontMono-Regular.ttf`, `SymbolsNerdFont-LICENSE` | [Nerd Fonts](https://github.com/ryanoasis/nerd-fonts) `v3.4.0` `NerdFontsSymbolsOnly.zip` (MIT), checksum-pinned |

The Nerd Font is a fallback for the terminal: it holds only symbols (powerline
arrows, file, folder and git icons that shell prompts such as starship and
powerlevel10k draw), so text keeps the system's monospace font. Browsers fetch
it only when a symbol in its `unicode-range` is on screen.
