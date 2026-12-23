# setu for Android

A native Android app (Android 11 and later) that joins setu terminals and
keeps them connected in the background, which a browser tab cannot. How it
behaves, and why, is in [docs/src/android.md](../docs/src/android.md).

## How it is built

- **The Go core** (`mobile/setukit`) is the same code as `setu join`
  (`internal/client`), bound with gomobile, shared with the iOS app.
  Signaling, encryption, passwords, device keys, pairing and resuming all
  come from there.
- **The app** (`android/app`) is Kotlin and Jetpack Compose. It holds the
  screens, the Android Keystore device key, encrypted storage and a
  foreground service that keeps terminals connected.
- **The terminal** is drawn by xterm.js, the pinned copy the web client uses
  (`web/vendor`), in a locked-down WebView: the build copies it only after
  checking `web/vendor/SHA256SUMS`, the page loads nothing but its own
  files, and it talks to the app only over an origin-restricted message
  channel. The connection itself stays native.

```
android/app/src/main
  java/.../SetuApp.kt          process: storage, sessions, lifecycle, lock
  java/.../core/               SecureStore (Keystore AES-GCM file), DeviceKey
                               (Keystore/StrongBox P-256), Hosts and settings
  java/.../session/            TerminalSession (one terminal: core, state,
                               output ring), SessionRegistry (lifecycle,
                               network), SessionService (foreground service)
  java/.../ui/                 MainActivity (hosts, add, settings), Scan (QR),
                               TerminalActivity + TerminalWeb (WebView bridge)
  assets/terminal/             the terminal page (xterm.js is added at build)
android/app/src/test           JVM unit tests
android/test/terminal-page.mjs the terminal page in headless Chromium
```

## Building

With JDK 17, the Android SDK (`ANDROID_HOME`) and NDK, and the Go version in
`go.mod`:

```sh
android/scripts/build-core.sh                  # Go core -> android/app/libs/setukit.aar
cd android && ./gradlew assembleDebug          # -> app/build/outputs/apk/debug/
./gradlew testDebugUnitTest lintDebug          # unit tests and lint
node android/test/terminal-page.mjs            # the terminal page (needs playwright)
```

CI (`.github/workflows/android.yml`) runs all of this on pull requests and
keeps the debug APK as a build artifact. It also runs `test/emulator.sh` on an
emulator against a real share, with the `minified` build: shrunk and optimized
like a release, plus the debug build's hook that lets the test open an invite.

## Releases

Every setu release attaches a signed APK (`setu-vX.Y.Z-android.apk`), listed
in the release's signed `SHA256SUMS`. An app can only update to an APK signed
with the same key, so the key must never change and must never leak. Create
it once:

```sh
keytool -genkeypair -v -keystore setu-release.jks -alias setu \
  -keyalg EC -groupname secp256r1 -sigalg SHA256withECDSA -validity 36500 \
  -dname "CN=setu"
base64 -w0 setu-release.jks     # macOS: base64 -i setu-release.jks
```

Then add these repository secrets (Settings > Secrets and variables >
Actions), and keep an offline backup of the keystore and its passwords:

| Secret | Value |
| --- | --- |
| `SETU_ANDROID_KEYSTORE` | the base64 output above |
| `SETU_ANDROID_KEYSTORE_PASSWORD` | the keystore password |
| `SETU_ANDROID_KEY_ALIAS` | `setu` |
| `SETU_ANDROID_KEY_PASSWORD` | the key password (the same as the keystore's unless you chose another) |

Without `SETU_ANDROID_KEYSTORE` a release goes out without the APK, with a
warning: an APK signed with a throwaway key would strand everyone who
installed it.
