# Android app

The setu Android app joins shares from a phone or tablet, like the browser
client, but keeps your terminals connected when you switch apps, turn the
screen off or move between Wi-Fi and mobile data. A browser tab loses its
connection in all three cases.

It joins with the same Go code as `setu join`, so passwords, device keys,
pairing, verification codes and resuming work exactly as described in
[Joining a session](joining.md) and the [Security model](security.md). It
needs Android 11 or later.

## Installing

Every [release](https://github.com/dmdhrumilmistry/setu/releases) has a
signed APK, `setu-vX.Y.Z-android.apk`:

1. Open the release on the phone and download the APK.
2. Open it. Android asks you to allow installing apps from your browser (or
   file manager) the first time; allow it for this install.
3. Later releases install over it the same way and keep your saved
   computers.

To check the download first, compare its SHA-256 with the release's
`SHA256SUMS`, which is signed with the same key `setu upgrade` verifies.

## Adding a computer

On the computer, start a share as usual (`setu share`, or `setu service link
<profile>` for the always-on service), then in the app tap **+** and either
scan the QR code, tap **Paste**, or use **Share > setu** from your camera or
browser. Give it a name and tap **Add**.

The link is stored encrypted with a key in the Android Keystore that cannot
leave the phone, and it is excluded from backups and device transfers. The
pairing link that `setu service pair` prints carries a one-time code, and
pairs the phone on its first connection. The code is then used up, so the
app keeps only the link without it.

Tap a computer to open its terminal. The first time, the share may ask for
its password or a pairing code. After that, a computer that remembers
devices lets this phone in without one.

## Using the terminal

- **Type a command** in the bar at the bottom with your phone's keyboard,
  then tap **Send**: it goes to the computer followed by Enter (an empty
  Send is just Enter). Several lines go as one paste. You can also tap the
  terminal (or the ⌨ key) and type into it directly, which full-screen
  programs like editors need.
- Above it, a row of keys a phone keyboard lacks: Esc, Tab, Ctrl, the
  arrows, ^C, ^D, ^Z, ^L, ^R, Home, End, Page Up and Down, and common
  symbols. Swipe it sideways for more. Ctrl applies to the next key.
- Swipe up and down to scroll back. In full-screen programs a swipe scrolls
  the program instead.
- The **⋮** menu has **Paste** (bracketed when the program asks for it),
  **Copy screen**, **Connection details**, text size and **Disconnect**.
- **Connection details** shows the **verification code**: compare it with
  the code `setu share` prints for your connection. If they differ, someone
  is in the middle, so disconnect.
- Prompts that use Nerd Font icons (starship, powerlevel10k, oh-my-posh)
  draw properly: the app carries the Nerd Font symbols, so you need no font
  on the phone.
- View-only links show the terminal without a keyboard.

Up to eight terminals can be open at once.

## Remote desktops

Invites from `setu desktop` open the remote computer's screen instead of a
terminal. The app shows it with the same viewer as the web client, so
everything in [Remote desktop](desktop.md#using-it) works the same: tap to
click, drag with one finger to drag, press and hold to right-click, drag
with two fingers to scroll, **Keyboard** to type, **Send keys...** for shortcuts, the clipboard
panel, display and quality switches, and the remote computer's sound when the
host shares it. The connection stays in the background like a terminal's;
the screen repaints when you come back.

## In the background

Android lets an app keep working while it shows a notification, so the app
keeps every open terminal connected for as long as it is open, with a
**"N terminals connected"** notification. Its **Disconnect all** button
closes them.

| When | What happens |
| --- | --- |
| You switch apps or turn the screen off | The terminals stay connected. With **Stay connected with the screen off** (on by default) the app keeps the phone awake enough to answer; turn it off to save battery, and terminals reconnect when you return. |
| Wi-Fi changes to mobile data, or back | The app checks every connection at once and resumes those whose path died, without a password; the computer sends only the output you missed. |
| The connection drops anyway | The app reconnects by itself. Because it told the computer it was in the background, the computer holds the session for an hour. |
| Android stops the app | Android restarts it, and it resumes your sessions from where they were. |

Some phone makers stop background apps more aggressively than Android does.
If terminals disconnect with the screen off, open **Settings > Battery
optimization settings** in the app and set setu to **Unrestricted**.

With **Alerts** on, the app tells you when a command finishes, the terminal
rings its bell, or a session needs a password while you are in another app.
Alerts name the computer, never terminal output.

## Security

- **Encrypted, on this phone only.** Invite links and resume tokens are
  stored in one file encrypted with AES-256-GCM, with a key in the Android
  Keystore that cannot be exported. Backups and device transfer are off.
- **Device key in secure hardware.** The key hosts recognise this phone by is
  generated in the Keystore (in StrongBox when the phone has one) and cannot
  leave it. **Settings > This device** shows its fingerprint, for `setu share
  --trust-device`, and where it is kept.
- **Screenshots.** Screenshots work everywhere by default. Turn on **Hide
  terminals** to keep terminals out of screenshots, screen recordings and the
  recent apps screen.
  **Require unlock** asks for your fingerprint, face or screen lock when the
  app opens or comes back; terminals stay connected while it is locked.
- **A sealed terminal page.** xterm.js runs in a WebView that loads only the
  app's own files (checked against the same checksums as the web client),
  cannot navigate, has no storage, and talks only to the app. Programs on the
  computer cannot read or set the phone's clipboard.
- **TLS to relays.** Only `wss://` relays, verified against the system's
  certificate authorities (never user-installed ones). No plain-text traffic.
- **No server, no tracking.** The app talks to the relays named in the link
  and to your computer, nothing else.

## Troubleshooting

**Terminals disconnect with the screen off**: turn on **Stay connected with
the screen off**, and set setu to **Unrestricted** in battery settings.

**"Cannot reach the computer"**: the computer is not answering. Check that
`setu share` (or the service) is running, then tap the banner to try again.

**"Update Android System WebView"**: the terminal needs a WebView from 2020
or later. Update it from the Play Store or your phone's app store.

**A remote desktop looks frozen after switching apps**: it repaints when
the app is in front again. If it stays frozen, the computer may have stopped
`setu desktop`; check the connection details.
