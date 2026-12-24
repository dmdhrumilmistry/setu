#!/bin/sh
# Runs the app (the minified build, or a debug one) on an Android emulator against a real `setu share` over
# the public relays, the way a person would use it, and saves screenshots
# and the log to android/build/emulator/: the host list, the terminal with
# live output, typing, the terminal after the screen was off (output must
# have kept coming), after Play services restarted and after Android stopped
# the app (it must come back to the terminal), and a remote desktop. Fails
# if what is typed does not reach the share, or if the app crashed.
# Needs: adb with one device that allows `adb root` (not a Play Store image),
# $APK, the invite link in $LINK_FILE, the file the share writes each line it
# reads to in $TYPED_FILE, and optionally a `setu desktop` invite in
# $DESK_LINK_FILE.
set -eu

pkg=io.github.dmdhrumilmistry.setu
out=android/build/emulator
mkdir -p "$out"
shot() { sleep "${2:-0}"; adb exec-out screencap -p > "$out/$1.png"; echo "screenshot $1"; }
dump() { adb exec-out uiautomator dump /dev/tty 2>/dev/null | sed 's/UI hierchary dumped.*//' || true; }
finish() {
  code=$?
  adb logcat -d > "$out/logcat.txt" || true
  if grep -q "FATAL EXCEPTION" "$out/logcat.txt"; then
    grep -A 30 "FATAL EXCEPTION" "$out/logcat.txt" | head -60
    echo "::error::the app crashed"
    code=1
  fi
  exit "$code"
}
trap finish EXIT

# on_terminal WHEN: the terminal must be the screen in front, within 30s.
on_terminal() {
  for i in $(seq 1 30); do
    if adb shell dumpsys activity activities | grep -E "topResumedActivity|mResumedActivity" | grep -q "$pkg/.ui.TerminalActivity"; then return 0; fi
    sleep 1
  done
  adb shell dumpsys activity activities | grep -E "ResumedActivity" || true
  shot "failed-$1"
  echo "::error::the terminal is not on screen $1"
  exit 1
}

# type_line WORD WHEN: types a word and Enter, which must reach the share. A
# few tries: the app reconnects first, and the emulator can drop keys.
type_line() {
  for i in $(seq 1 6); do
    on_terminal "$2"
    adb shell input tap $((w / 2)) $((h / 3))
    sleep 1
    adb shell input text "$1"
    adb shell input keyevent 66
    for j in $(seq 1 5); do
      if grep -q "$1" "$TYPED_FILE" 2>/dev/null; then echo "typed $2: ok"; return 0; fi
      sleep 1
    done
  done
  shot "failed-$2"
  echo "::error::typing did not reach the share $2"
  exit 1
}

# Who uses Play services' font provider: Android stops an app along with a
# provider it uses.
fonts() { adb shell dumpsys activity providers com.google.android.gms | grep -E "$pkg" | sort | uniq -c || true; }

adb wait-for-device
adb root
sleep 2
adb wait-for-device
adb shell settings put global window_animation_scale 0
adb shell settings put global transition_animation_scale 0
adb shell settings put global animator_duration_scale 0
adb install -r "$APK"
adb shell pm grant "$pkg" android.permission.POST_NOTIFICATIONS || true
adb logcat -G 16M || true
adb logcat -c

link=$(head -n 1 "$LINK_FILE")
size=$(adb shell wm size | sed 's/.*: //')
w=${size%x*}; h=${size#*x}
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
type_line hello after-opening
shot 3-typed 3

# Screen off for a while, then back: output must continue (no frozen screen).
adb shell input keyevent 223
sleep 20
adb shell input keyevent 224
adb shell wm dismiss-keyguard || true
shot 4-after-screen-off 5
type_line awake after-screen-off

# Play services restarts itself at times, to update for example, and Android
# may stop the app with it. Whether it does or not, the terminal must still
# be there and work.
echo "font provider clients:"; fonts
adb shell kill -10 "$(adb shell pidof "$pkg")" # SIGUSR1: collect garbage
sleep 5
echo "font provider clients after a garbage collection:"; fonts
before=$(adb shell pidof "$pkg")
adb shell pkill -9 -f com.google.android.gms.persistent
sleep 5
[ "$(adb shell pidof "$pkg" || true)" = "$before" ] && echo "the app survived Play services" || echo "the app was stopped with Play services"
type_line services after-play-services-restarted
shot 5-after-play-services 2

# The same with the app stopped for certain, more than a minute later: the
# app goes back to a terminal by itself only once a minute.
sleep 60
adb shell kill -9 "$(adb shell pidof "$pkg")"
sleep 3
type_line stopped after-the-app-was-stopped
shot 6-after-stopped 2

# A remote desktop (setu desktop on Xvfb, with a clock): the app switches to
# the desktop page, the screen is drawn, and a tap is input for the host.
if [ -n "${DESK_LINK_FILE:-}" ]; then
  desk=$(head -n 1 "$DESK_LINK_FILE")
  adb shell "am start -W -n $pkg/.DebugOpenActivity --es link '$desk' --es name 'CI desktop'"
  shot 7-desktop 30
  adb shell input tap $((w / 2)) $((h / 2))
  shot 8-desktop-tap 5
fi

dump > "$out/ui.xml" || true
echo "emulator test: ok"
