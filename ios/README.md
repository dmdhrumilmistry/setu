# setu for iOS

A native iPhone and iPad app that joins setu terminals. It exists because a
browser tab loses its connection when you switch apps or turn the screen
off; the app keeps the session through both. How it behaves in the
background, and why, is in [docs/src/ios.md](../docs/src/ios.md).

## How it is built

- **The Go core** (`mobile/setukit`) is the same code as `setu join`
  (`internal/client`), bound to Swift with gomobile: signaling, encryption,
  password, device and pairing proofs, resuming. The app has no second
  implementation of anything security-relevant. It is a separate Go module so
  gomobile's dependency stays out of the `setu` binary.
- **The app** (`ios/Setu`) is SwiftUI, iOS 17+, with
  [SwiftTerm](https://github.com/migueldeicaza/SwiftTerm) (pinned to an exact
  version) for the terminal. It holds the screen, the keyboard, the Keychain,
  the Secure Enclave device key and the app lifecycle.

```
ios/Setu
  App/       SetuApp: scenes, app model, lock, notification taps
  Core/      Keychain, Secure Enclave DeviceKey, HostStore, Settings, DeviceInfo
  Session/   SessionController (one terminal), SessionManager (lifecycle,
             background), bridges to the core, background task / refresh /
             network monitoring / notifications
  UI/        host list, terminal screen, prompts, add/scan, settings
ios/SetuTests  unit tests (simulator)
mobile/setukit the Go core and its tests (real host, PTY and WebRTC)
```

## Building

On a Mac with Xcode 16 or later, the Go version in `go.mod`, and
[XcodeGen](https://github.com/yonaskolb/XcodeGen) (`brew install xcodegen`):

```sh
ios/scripts/build-core.sh      # Go core -> ios/Frameworks/Setukit.xcframework
cd ios && xcodegen generate    # -> Setu.xcodeproj
open Setu.xcodeproj
```

Set your team under Signing & Capabilities (or `DEVELOPMENT_TEAM` in
`project.yml`), and change the bundle identifier to one you own. Then run on
a device, or Product > Archive for TestFlight. App Store Connect asks about
encryption: setu uses standard algorithms (TLS, AES-GCM, ECDSA, HKDF,
PBKDF2) for authentication and end-to-end encryption; answer for your own
distribution.

Tests:

```sh
cd mobile && go test -race ./...                       # the core, against a real host
cd ios && xcodebuild test -project Setu.xcodeproj -scheme Setu \
  -destination 'platform=iOS Simulator,name=iPhone 16'  # the app
```

CI (`.github/workflows/ios.yml`) does all of this on every pull request that
touches the app or the client code it shares.

Every setu release also attaches an unsigned IPA
(`setu-vX.Y.Z-ios-unsigned.ipa`, in the signed `SHA256SUMS`), for sideloading
tools such as AltStore or Sideloadly to sign with the installer's Apple ID.
For App Store or TestFlight distribution, archive and sign it with your own
developer account.
