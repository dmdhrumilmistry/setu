# Security model

setu gives another device **a live shell on your machine**, often one running an
AI agent with access to your files and credentials. Treat every invite link like
an SSH private key.

## What protects you

| Layer | How |
| --- | --- |
| Invite secret | 256 random bits per share, carried only in the URL fragment (`#k=...`), which browsers never send to the page's web server. The web page removes it from the address bar and history as soon as it loads. |
| Signaling privacy | Every relay message is AES-256-GCM encrypted with a key derived (HKDF-SHA256) from the secret. Relays see a random room id, throwaway public keys, message sizes and timing, nothing else. |
| Signaling integrity | Each message is bound to its room, sender and recipient; nostr events are signed. The host drops stale (more than 2 minutes), replayed and rate-limited messages, and answers from any key other than the one that asked to join. |
| Transport | WebRTC DTLS 1.2+ end to end between the two peers. Nothing else carries terminal bytes. STUN only learns your public address. |
| Verification code | Both sides show a 6-digit code derived from both DTLS certificates. Different codes mean someone is in the middle. |
| Password | A second factor. The host sends a salt, a PBKDF2-SHA256 work factor (200,000 iterations; clients refuse less than 100,000) and a fresh nonce; the client answers with an HMAC bound to both certificates. The password never crosses the wire and a proof cannot be replayed. 5 failures lock the share for 10 minutes; 20 disable the invite. |
| Roles | View-only links are separate secrets. The host decides each client's role from which secret decrypted the request, never from what the client claims. |
| Recordings | `--record` and `--record-dir` write asciicast files that never replace a file and are readable only by you. They hold what the terminal showed (not keystrokes), which can include secrets, so treat them like the terminal itself. |
| Idle timeout | `--idle-timeout 15m` disconnects a control client that sent no input (typing, mouse, clipboard, uploads) for that long, after a warning a minute before, so a forgotten tab does not stay an open door. Watching is not input; view-only clients are not affected. The `MaxIdleTime` policy sets a maximum. |
| File upload | Control clients only, on a channel of its own. Files go to one folder under a cleaned name (no folders, control characters or reserved names), never replace a file, are readable only by the host user, are capped at 2 GiB, and are deleted if the transfer breaks. Each is logged with its SHA-256. `--no-upload` or the `DisableFileTransfer` policy turns uploads off. |
| Remote desktop | `setu desktop` uses the same links, passwords, approval and audit log. View-only clients cannot send input, receive the clipboard or switch displays, enforced by the host. Keys and buttons a client holds are released when it leaves. Clipboard contents and keystrokes are never logged, only sizes and counts. The `DisableDesktop` policy turns it off. Sound is shared only with `--audio`, only with viewers who turn it on, and never includes the microphone; the `DisableAudio` policy turns it off. |
| Admission | `--max-clients`, `--once`, `--expire`, `--approve`. Handshakes must finish within 2 minutes, and at most 3 can be pending. |
| Reconnects | A client whose connection drops (a phone switching between Wi-Fi and mobile data, a laptop waking up) resumes the same session automatically. When it becomes ready the host hands it a random 256-bit resume token over the encrypted data channel; the client keeps it in memory only, and the host stores only a hash. The token stands in for the password and approval on reconnect, is bound to the same invite (role and personal key) and to the client's device key, works once (every reconnect gets a new one) and expires 10 minutes after the connection is lost, or an hour if the client had said its tab was in the background. With "Keep a session going" on (the default), the web client keeps the invite and the current token in `sessionStorage`, so a reload, or a tab the browser discarded in the background, resumes too. That storage belongs to the one tab, is deleted when the tab closes, expires after an hour away, and is wiped when the session ends or you press **Leave**. Because the token is bound to the device key, with "Remember this device" off a reload asks for the password again. A wrong token counts as a failed login. A client disconnected by `--idle-timeout` loses its token, so it must log in again, and reconnecting does not reset its idle clock. After `--once` or `--expire`, the host keeps listening only for clients holding a live token, and only until the last one expires. Reconnect attempts back off exponentially (with jitter) up to 30 seconds apart. |
| Remembered and paired devices | A device that proves the password with a verified device key is remembered (tied to the invite key it used), so it is not asked again: in memory for `setu share`, in the owner-only `devices.json` for the service. Every later join still needs the link *and* a fresh signature by that non-extractable key over the connection's nonce and DTLS fingerprints. `--password-every-join` and the `PasswordEveryJoin` policy turn this off, and changing a service password forgets devices remembered by the old one. Service profiles default to paired devices only: a new device proves a single-use, expiring 60-bit pairing code (`setu service pair`; only a PBKDF2 verifier is stored, wrong codes count toward the lockout). Removing a device disconnects it within seconds and invalidates its resume token. Policies can require pairing (`RequireDevicePairing`), cap code lifetime (`MaxPairingTime`) and the number of devices (`MaxDevicesPerProfile`). |
| Alerts, device expiry, doctor | The host shows a desktop notification whenever someone connects, a device pairs or logins keep failing (on for the service and for unattended shares; the text is passed to the notifier as arguments, never as script). Service devices unused for 90 days are forgotten (`--device-idle`, policy `MaxDeviceIdle`). `setu doctor` reports risky settings with the command that fixes each one, and `--json` output for compliance checks. |
| Updates | `setu upgrade` and the service's automatic updates (on by default; policies `DisableUpdate`, `AutoUpdate`, `UpdateVersion`, `UpdateURL`) download over https, verify the release's `SHA256SUMS` and, in builds that carry the release key, its ed25519 signature (unsigned releases are then refused), run the new binary once, and swap it in with an atomic rename. Running shares keep their binary; the service restarts into the new one only when nobody is connected and no session can be resumed. Development builds are never updated automatically. |
| Hygiene | `SETU_PASSWORD`, `SETU_TURN_PASSWORD` and audit collector headers are removed from the environment before the shared command starts. Link files and session directories are owner-only. Terminal output is flow-controlled: the command is slowed to what clients can take rather than buffered, and a client that stops draining for 5 seconds is disconnected. |
| Web client | No third-party code at runtime: libraries are vendored and checksum-pinned, a strict Content Security Policy allows only same-origin scripts, and the page refuses to run in a frame. |
| iOS app (`ios/`) | Joins with the same Go code as `setu join` (bound with gomobile), so it adds no second implementation of the protocol or its checks. Invite links, resume tokens and the device key's handle live only in the Keychain as "this device only, after first unlock": never in iCloud Keychain, backups, files or preferences. The device key is generated in the Secure Enclave and cannot leave it; the Go core verifies every signature against the public key before sending it. A link's one-time pairing code is used for the first connection and never stored. Only `wss://` relays are accepted (plain `ws://` on loopback only). The app switcher shows a cover instead of the terminal, Face ID can be required to open the app, and notifications name the computer, never terminal output. Programs on the host can set the phone's clipboard (OSC 52) only when the user allows it, as local-only text that expires after two minutes, and can never read it; tapping a link opens only `http(s)`. Output is drawn with backpressure (at most a few batches wait for the screen), so a fast program cannot grow the app's memory, and the terminal's image cache is capped at 16 MiB. In the background the app tells the host it is hidden (the hour-long resume grace above) and closes its connection before iOS suspends it; see [the iOS guide](ios.md#in-the-background). |
| Device keys | Each client signs every connection with a P-256 device key (a non-extractable WebCrypto key in browsers, an owner-only file for `setu join`). The signature covers the host's nonce and both DTLS fingerprints, so it cannot be replayed. With `--approve`, hosts can trust device fingerprints (`--trust-device`, or answering "always"); trust lives in memory for the share. Unattended shares admit only trusted devices. A bad device signature counts as a failed login. |
| Personal keys | With the [service](service.md), each person can have their own key; identity comes from which key decrypted the request. |
| Audit log | Connections, admission decisions and submitted commands go to your collector over TLS, off the machine within about a second. See [Audit logging](audit.md). |
| Block and allow lists | Rules that keep a device key, a person or a network out, or let only them in, checked at login, on reconnect and while connected. Unreadable rules make a share admit nobody. See [Block and allow lists](dashboard.md#block-and-allow-lists). |
| Dashboard | `setu dashboard` listens on a loopback address only, and only while it runs. Its link carries a one-time 256-bit token in the fragment, traded for an `HttpOnly`, `SameSite=Strict` session cookie; every change needs a CSRF token and a same-origin JSON request, requests naming any other host are refused (DNS rebinding), and the page has a strict CSP and cannot be framed. It never shows links, keys or verifiers. The service and background shares answer it over a control socket in their owner-only directories. See [Dashboard](dashboard.md). |
| Managed policy | Administrators can enforce requirements on every device; a broken or tampered policy fails closed. See [MDM and managed policy](mdm.md). |

## What does not protect you

* **Anyone with a control link (and the password, if set) gets a shell.** Do
  not paste links into chats, issue trackers or AI prompts. Use a password for
  anything long-lived, and `--once` or `--expire` for one-off sharing.
* **The hosted web page is code you trust.** Whoever controls the GitHub Pages
  site could ship JavaScript that leaks secrets. If that matters, self-host
  `web/`, pin a fork, or use `setu join` from a terminal.
* **A malicious host can send terminal escape sequences** to a `setu join`
  client, as with ssh. Join only hosts you trust.
* **Metadata.** Relays and STUN servers learn your IP address and when you
  connect. The host learns your network address and, unless you use
  `--anonymous`, your device details.
* **Availability.** Relays can drop messages. That causes a failed connection,
  never a compromise. Use `--relay` to pick relays, or `--manual` to use none.
* **The audit log is evidence, not prevention.** Commands are rebuilt from
  keystrokes; the agent's own actions are not keystrokes; redaction is pattern
  based; and on Windows password prompts rely on redaction alone.
* **A desktop control link is your whole computer.** Anyone holding it (and
  the password) can do anything you can do at the keyboard. Use `--password`,
  and `--once` or `--expire` for one-off help.
* **The agent itself.** setu shares the terminal exactly as it is. Run agents
  with the permissions you would grant them locally.

## Reporting a vulnerability

Please open a private security advisory on GitHub (**Security > Report a
vulnerability**) rather than a public issue.
