# iPhone and iPad app

The setu app joins shares from an iPhone or iPad, like the browser client,
but keeps your session when you switch apps, lock the phone or change
networks. A browser tab loses its connection in all three cases.

The app is built from this repository (`ios/`). It joins with the same Go code
as `setu join`, so passwords, device keys, pairing, verification codes and
resuming work exactly as described in [Joining a session](joining.md) and the
[Security model](security.md).

## Getting the app

There is no App Store listing yet. Two ways to install it:

**From a release.** Every [release](https://github.com/dmdhrumilmistry/setu/releases)
has `setu-vX.Y.Z-ios-unsigned.ipa`. iOS installs only apps signed for your
device, so install it with a sideloading tool such as AltStore or
Sideloadly, which signs it with your own Apple ID. With a free Apple ID the
signature lasts seven days, and the tool renews it; a paid developer account
lasts a year. The IPA's SHA-256 is in the release's signed `SHA256SUMS`.

**From source**, on a Mac with Xcode: follow
[ios/README.md](https://github.com/dmdhrumilmistry/setu/blob/main/ios/README.md)
(`ios/scripts/build-core.sh`, then `xcodegen generate` in `ios/`), set your
Apple developer team and a bundle identifier you own, then run it on your
phone or archive it for TestFlight.

## Adding a computer

On the computer, start a share as usual (`setu share`, or `setu service link
<profile>` for the always-on service), then in the app tap **+** and either
scan the QR code or paste the link. Give the computer a name and tap **Add**.

The app keeps the link in the iOS Keychain, on this phone only: it is never
synced to iCloud or included in backups. The pairing link that `setu service pair` prints carries a one-time code,
and pairs the phone on its first connection. The code is then used up, so the app keeps only the link without
it.

Tap a computer to open its terminal. The first time, the share may ask for its
password or a pairing code. After that, a computer that remembers devices lets
this phone in without one.

## Using the terminal

- The keyboard has a row of extra keys above it: Esc, Ctrl, Tab and the
  arrows. Ctrl applies to the next key you type.
- Touch and hold to select text, then copy it. **Paste** is in the **⋯** menu;
  it uses bracketed paste when the program asks for it, so a shell does not run
  pasted lines one by one.
- **⋯ > Connection details** shows the **verification code**. Compare it with
  the code `setu share` prints for your connection. If they differ, someone is
  in the middle, so disconnect.
- **⋯ > Text size** changes the font. The screen stays on while a terminal is
  open (Settings > Keep the screen on).
- Prompts that use Nerd Font icons (starship, powerlevel10k, oh-my-posh)
  draw properly: the app carries the Nerd Font symbols, so you need no font
  on the phone.
- View-only links show the terminal without a keyboard.

Up to eight terminals can be open at once. Each keeps its screen while you
move between them or leave the app.

## Remote desktops

Invites from `setu desktop` open the remote computer's screen instead of a
terminal. The app shows it with the same viewer as the web client, so
everything in [Remote desktop](desktop.md#using-it) works the same: tap to
click, drag with one finger to drag, press and hold to right-click, drag
with two fingers to scroll, **Keyboard** to type, **Send keys...** for shortcuts, the clipboard
panel, display and quality switches, and the remote computer's sound when the
host shares it. In the background it behaves like a terminal, and the screen repaints when
you come back.

## In the background

The command runs on your computer, not on the phone, so it never stops
because of what the phone does. What the app manages is your connection to it.

iOS does not let an app hold a network connection open indefinitely after you
leave it. setu has no server that could wake the app, so it works within
those limits:

| When | What happens |
| --- | --- |
| You switch to another app or lock the phone | The terminal stays connected for as long as iOS allows (usually about 30 seconds). Coming back within that time, nothing was interrupted. |
| Background time runs out | The app tells the computer it is going away and closes the connection. The computer holds the session for **an hour** (ten minutes for a client that was not in the background). |
| You come back | The app reconnects at once, without a password or approval, and the computer sends only the output you missed. If more output came than it keeps (the last 256 KiB), the screen is redrawn from what it kept. |
| iOS checks in on the app (background app refresh) | The app reconnects for a few seconds, which restarts the computer's hour, and can notify you that a command finished or rang the terminal bell. iOS decides how often this happens, based on how often you use the app, and it happens less often in Low Power Mode. |
| iOS terminated the app meanwhile | The next launch resumes your sessions and redraws their screens. |
| Wi-Fi changes to mobile data, or back | The app notices the change and checks the connection at once, then resumes it if the old path died. |

To be told when a command finishes, turn on **Settings > In the background >
Alerts**. Alerts name the computer, never terminal output, because they appear
on the lock screen.

If you are away for longer than the computer holds the session (an hour with
no background refresh in between), the app joins again when you come back.
A computer that remembers this phone lets it straight back in, and the
command, which kept running, is still there.

## Security

- **Keychain only.** Invite links, resume tokens and the device key's handle
  are stored in the Keychain as "this device only, after first unlock". They
  are never in iCloud Keychain, backups or files. Settings are the only thing
  in app preferences.
- **Device key in the Secure Enclave.** The key hosts recognise this phone by is
  created inside the Secure Enclave and can only be used there. **Settings >
  This device** shows its fingerprint, for `setu share --trust-device`. **Make a
  new device key** makes every computer treat the phone as new.
- **Nothing on screen when you are away.** The app switcher shows a cover, not
  your terminal. **Require Face ID** asks for Face ID or the passcode when the
  app opens or comes back. Sessions stay connected while the app is locked.
- **Clipboard.** Programs on the computer can set the phone's clipboard
  (OSC 52) only if you allow it in Settings. Text set that way stays on this
  phone (no Universal Clipboard) and is cleared after two minutes. The
  computer can never read the phone's clipboard.
- **Links.** Tapping a link in the terminal opens only `http` and `https`
  links.
- **Relays.** The app accepts only `wss://` relays, as the web client does.
- **No server, no tracking.** The app talks to the relays named in the link and
  to your computer, nothing else. It collects no data.

## Troubleshooting

**"Cannot reach the computer"**: the computer is not answering. Check that
`setu share` (or the service) is still running and that the phone has a
network connection, then tap the banner to try again.

**Asked for the password again after a long time away**: the computer
stopped holding the session (more than an hour without a check-in, or the
share restarted). Shares started with `--password-every-join` always ask.

**Background alerts never arrive**: check that notifications for setu are
allowed in iOS Settings, and that Background App Refresh is on for setu
(Settings > General > Background App Refresh). iOS runs it less often for
apps you rarely open.

**A remote desktop looks frozen after switching apps**: it repaints when
the app is in front again. If it stays frozen, the computer may have stopped
`setu desktop`; check the connection details.
