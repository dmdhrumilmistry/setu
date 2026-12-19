#!/bin/sh
# Runs the debug APK on an Android emulator against a real `setu share` over
# the public relays, the way a person would use it, and saves screenshots
# and the log to android/build/emulator/: the host list, the terminal with
# live output, typing, the terminal after the screen was off (output must
# have kept coming), and a remote desktop. Fails if the app crashed.
# Needs: adb with one device, $APK, the invite link in $LINK_FILE, and
# optionally a `setu desktop` invite in $DESK_LINK_FILE.
set -eu

pkg=io.github.dmdhrumilmistry.setu
out=android/build/emulator
mkdir -p "$out"
shot() { sleep "${2:-0}"; adb exec-out screencap -p > "$out/$1.png"; echo "screenshot $1"; }
dump() { adb exec-out uiautomator dump /dev/tty 2>/dev/null | sed 's/UI hierchary dumped.*//' || true; }

adb wait-for-device
adb shell settings put global window_animation_scale 0
adb shell settings put global transition_animation_scale 0
adb shell settings put global animator_duration_scale 0
adb install -r "$APK"
adb shell pm grant "$pkg" android.permission.POST_NOTIFICATIONS || true
adb logcat -c

link=$(head -n 1 "$LINK_FILE")
# Save the invite without opening it, and look at the host list.
adb shell "am start -W -n $pkg/.DebugOpenActivity --es link '$link' --es name 'CI computer' --ez open false"
adb shell am start -W -n "$pkg/.ui.MainActivity"
shot 1-hosts 3

# Open the terminal and wait for the host's output.
adb shell "am start -W -n $pkg/.DebugOpenActivity --es link '$link' --es name 'CI computer'"
ok=0
for i in $(seq 1 45); do
  sleep 2
  if dump | grep -q "tick"; then ok=1; break; fi
done
shot 2-terminal 1
[ "$ok" = 1 ] || echo "::warning::no terminal output seen in the accessibility tree after 90s"

# Type a line (the host echoes it as got:<line>).
size=$(adb shell wm size | sed 's/.*: //')
w=${size%x*}; h=${size#*x}
adb shell input tap $((w / 2)) $((h / 3))
sleep 1
adb shell input text "hello"
adb shell input keyevent 66
shot 3-typed 3

# Screen off for a while, then back: output must continue (no frozen screen).
adb shell input keyevent 223
sleep 20
adb shell input keyevent 224
adb shell wm dismiss-keyguard || true
shot 4-after-screen-off 5

# A remote desktop (setu desktop on Xvfb, with a clock): the app switches to
# the desktop page, the screen is drawn, and a tap is input for the host.
if [ -n "${DESK_LINK_FILE:-}" ]; then
  desk=$(head -n 1 "$DESK_LINK_FILE")
  adb shell "am start -W -n $pkg/.DebugOpenActivity --es link '$desk' --es name 'CI desktop'"
  shot 5-desktop 30
  adb shell input tap $((w / 2)) $((h / 2))
  shot 6-desktop-tap 5
fi

adb logcat -d > "$out/logcat.txt"
dump > "$out/ui.xml" || true
if grep -q "FATAL EXCEPTION" "$out/logcat.txt"; then
  grep -A 30 "FATAL EXCEPTION" "$out/logcat.txt" | head -60
  echo "::error::the app crashed"
  exit 1
fi
# Killed along with a process it depends on (Play services' font provider
# did this): the open terminals went with it.
if grep -E "Killing [0-9]+:$pkg/.*depends on provider" "$out/logcat.txt"; then
  echo "::error::the app was killed with a provider process it depends on"
  exit 1
fi
grep -q "tick" "$out/ui.xml" || echo "::warning::the terminal text is not in the accessibility tree; check the screenshots"
echo "emulator test: ok"
