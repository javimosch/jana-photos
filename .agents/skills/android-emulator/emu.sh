#!/usr/bin/env bash
# A throwaway jana-photos server and a headless Android emulator, in two containers on
# one Linux host with Docker and /dev/kvm. See SKILL.md. Dummy data only.
#
#   JANA_EMU_SH   command that runs a bash script given on stdin ON THE TEST HOST, as root
#                 (default "bash -s": this machine). e.g. "ssh HOST bash -s"
#   JANA_EMU_DIR  work folder on the test host (default /var/tmp/jana-emu); removed by down
set -euo pipefail
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../../.." && pwd)
RUN=${JANA_EMU_SH:-bash -s}
DIR=${JANA_EMU_DIR:-/var/tmp/jana-emu}
[[ $DIR =~ ^(/[A-Za-z0-9._-]+){2,}$ && $DIR != *..* ]] || { echo "JANA_EMU_DIR must be a plain absolute path, two levels or more" >&2; exit 2; }

# Runs stdin on the host. The braces make bash read all of it before running any, and
# nothing inside can then swallow the rest of the script.
host() {
    { printf '{\nset -euo pipefail\nD=%q\n' "$DIR"; cat <<'COMMON'
A() { docker exec jana-emu /sdk/platform-tools/adb "$@"; }
S() { docker exec -u user jana-server bash -c "$1"; }
free_mb() { df -BM --output=avail "$(dirname "$D")" | tail -1 | tr -dc 0-9; }
guard() { echo "disk free: $(free_mb) MB ($1)"; [ "$(free_mb)" -gt 1536 ] || { echo "STOP: under 1.5 GB free; run down" >&2; exit 9; }; }
COMMON
    cat; printf '\nexit 0\n} </dev/null\n'; } | $RUN
}

preflight() {
    host <<'EOS'
ok=1
need() { if eval "$2"; then echo "ok    $1"; else echo "FAIL  $1"; ok=0; fi; }
need "root" '[ "$(id -u)" = 0 ]'
need "docker answers" 'docker info >/dev/null 2>&1'
need "/dev/kvm" '[ -c /dev/kvm ]'
need "disk: 7 GB free ($(free_mb) MB)" '[ "$(free_mb)" -ge 7168 ]'
need "memory: 6 GB available" '[ "$(awk "/MemAvailable/{print int(\$2/1024)}" /proc/meminfo)" -ge 6144 ]'
need "no earlier run: $D and containers jana-server, jana-emu are absent" '[ ! -e "$D" ] && ! docker ps -a --format "{{.Names}}" | grep -qxE "jana-(server|emu)"'
echo "others here (leave them alone): $(docker ps -q 2>/dev/null | wc -l) running containers, $(who | wc -l) logins"
[ $ok = 1 ]
EOS
}

# Builds the program and an app signed with a key made for this run and thrown away.
build() {
    OUT=$(mktemp -d)
    trap 'rm -rf "$OUT" "$REPO/build"' EXIT
    (cd "$REPO" && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o "$OUT/jana-photos" .)
    (umask 077; head -c 24 /dev/urandom | base64 > "$OUT/pass")
    keytool -genkeypair -keystore "$OUT/key" -storepass:file "$OUT/pass" -keypass:file "$OUT/pass" -alias t \
        -keyalg RSA -keysize 2048 -validity 2 -dname CN=throwaway >/dev/null 2>&1
    (cd "$REPO" && JANA_KEYSTORE="$OUT/key" JANA_KEYSTORE_PASSFILE="$OUT/pass" ./build.sh >/dev/null)
    cp "$REPO/build/media-backup.apk" "$OUT/"
}

push() { # the built files, through the same channel as the commands
    { echo 'base64 -d <<"B64" | tar -xz -C "$D/dist"'; tar -cz -C "$OUT" jana-photos media-backup.apk | base64; echo B64; } | host
}

server() {
    host <<'EOS'
[ ! -e "$D" ] || { echo "$D exists: run down first" >&2; exit 1; }
mkdir -p "$D/dist" "$D/sdk"
touch "$D/.jana-emu"   # down removes only a folder with this mark
docker image inspect ubuntu:24.04 >/dev/null 2>&1 && touch "$D/had-image" || docker pull -q ubuntu:24.04 >/dev/null
EOS
    push
    host <<'EOS'
docker run -d --name jana-server -v "$D/dist:/dist:ro" ubuntu:24.04 sleep infinity >/dev/null   # no published ports
docker exec jana-server bash -c 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends ffmpeg curl >/dev/null && apt-get clean && useradd -m user && cp /dist/jana-photos /usr/local/bin/'
S 'cd ~ && mkdir -p photos/alice-camera/2025-06 && ffmpeg -loglevel error -f lavfi -i testsrc=s=640x480 -frames:v 1 photos/alice-camera/2025-06/IMG_20250614_120000.jpg && (umask 077; head -c 18 /dev/urandom | base64 > pass) && jana-photos setup -data data -media photos -user alice < pass >/dev/null && jana-photos index -media photos -db data/gallery.db -apply >/dev/null'
docker exec -d -u user jana-server bash -c 'cd ~ && exec jana-photos serve -data data -phone-url https://10.0.2.2:8791 -apk /dist/media-backup.apk -min-free-gb 1 >serve.log 2>&1'
for i in $(seq 50); do code=$(S 'curl -s -o /dev/null -w %{http_code} http://127.0.0.1:8090/api/stats' || true); [ "$code" = 401 ] && break; sleep 0.5; done
[ "$code" = 401 ] || { echo "server not answering as expected ($code)" >&2; S 'cat ~/serve.log' >&2; exit 1; }
echo "server up; without sign-in: 401"; guard "after the server"
EOS
}

emulator() {
    host <<'EOS'
# the emulator shares the server's network: 10.0.2.2 inside Android is the server
docker run -d --name jana-emu --network container:jana-server --device /dev/kvm --shm-size 1g -v "$D/sdk:/sdk" -v "$D/dist:/dist:ro" ubuntu:24.04 sleep infinity >/dev/null
docker exec jana-emu bash -c 'export DEBIAN_FRONTEND=noninteractive; apt-get update -qq && apt-get install -y -qq --no-install-recommends openjdk-17-jre-headless curl unzip ca-certificates libpulse0 libnss3 libx11-6 libxcomposite1 libxcursor1 libxdamage1 libxi6 libxtst6 libxrandr2 libasound2t64 libxkbfile1 libgl1 libdbus-1-3 >/dev/null && apt-get clean'
guard "after packages"
docker exec jana-emu bash -c 'cd /sdk && f=$(curl -sSf https://dl.google.com/android/repository/repository2-1.xml | grep -o "commandlinetools-linux-[0-9]*_latest.zip" | sort -t- -k3 -V | tail -1) && curl -sSfO https://dl.google.com/android/repository/$f && mkdir -p cmdline-tools && unzip -q $f -d cmdline-tools && mv cmdline-tools/cmdline-tools cmdline-tools/latest && rm $f'
# running this accepts the Android SDK licence terms; see SKILL.md
docker exec jana-emu bash -c 'M=/sdk/cmdline-tools/latest/bin/sdkmanager; yes | $M --sdk_root=/sdk --licenses >/dev/null 2>&1; $M --sdk_root=/sdk platform-tools emulator >/dev/null 2>&1'
guard "after the emulator"
docker exec jana-emu bash -c '/sdk/cmdline-tools/latest/bin/sdkmanager --sdk_root=/sdk "system-images;android-30;default;x86_64" >/dev/null 2>&1; rm -rf /sdk/.temp /sdk/.downloadIntermediates; test -f /sdk/system-images/android-30/default/x86_64/system.img'
guard "after the system image"
# The virtual phone's storage lives in memory: the emulator wants 1.2 x 6 GB free for it
# but writes well under 1 GB. Mount first, then restart so the container sees it.
docker stop -t 3 jana-emu >/dev/null
mkdir -p "$D/sdk/avd"
mount -t tmpfs -o size=7600m,mode=700 jana-avd "$D/sdk/avd"
docker start jana-emu >/dev/null
docker exec jana-emu bash -c 'export ANDROID_HOME=/sdk ANDROID_AVD_HOME=/sdk/avd; echo no | /sdk/cmdline-tools/latest/bin/avdmanager create avd -n t -k "system-images;android-30;default;x86_64" -d pixel_4 >/dev/null 2>&1; sed -i "s/^disk.dataPartition.size.*/disk.dataPartition.size=6G/" /sdk/avd/t.avd/config.ini'
docker exec -d jana-emu bash -c 'export ANDROID_HOME=/sdk ANDROID_AVD_HOME=/sdk/avd; exec /sdk/emulator/emulator -avd t -memory 2048 -no-window -no-audio -no-boot-anim -gpu swiftshader_indirect -no-snapshot -no-metrics >/sdk/emu.log 2>&1'
for i in $(seq 120); do
    [ "$(A shell getprop sys.boot_completed 2>/dev/null | tr -d '\r')" = 1 ] && break
    if grep -q FATAL "$D/sdk/emu.log" 2>/dev/null || [ $i = 120 ]; then echo "emulator did not boot" >&2; tail -5 "$D/sdk/emu.log" >&2; exit 1; fi
    sleep 4
done
echo "emulator booted"; guard "ready"
EOS
}

# Installs the app, adds dummy photos and opens a setup link. The screen then asks to
# connect: compare the certificate ending, and tap it yourself.
phone() {
    host <<'EOS'
A install -r /dist/media-backup.apk >/dev/null
A shell settings put global window_animation_scale 0
A shell settings put global transition_animation_scale 0
# granted here to save taps; leave these two lines out to test the permission screens
A shell appops set fr.intrane.mediabackup MANAGE_EXTERNAL_STORAGE allow
A shell dumpsys deviceidle whitelist +fr.intrane.mediabackup >/dev/null
docker exec jana-server bash -c 'mkdir -p /tmp/p && cd /tmp/p && for i in 1 2 3; do ffmpeg -loglevel error -y -f lavfi -i testsrc=s=$((800+i*16))x600 -frames:v 1 IMG_2026111${i}_09000${i}.jpg; done && ffmpeg -loglevel error -y -f lavfi -i testsrc2=s=640x480:d=4 -pix_fmt yuv420p VID_20261114_101500.mp4'
rm -rf "$D/photos"; docker cp jana-server:/tmp/p "$D/photos"
A shell mkdir -p /sdcard/DCIM/Camera
docker cp "$D/photos/." jana-emu:/tmp/phone-photos
A push /tmp/phone-photos/. /sdcard/DCIM/Camera/ >/dev/null
for f in $(A shell ls /sdcard/DCIM/Camera); do A shell am broadcast -a android.intent.action.MEDIA_SCANNER_SCAN_FILE -d file:///sdcard/DCIM/Camera/$f >/dev/null; done
echo "files on the phone: $(A shell find /sdcard/DCIM -type f | wc -l)"
S 'cd ~; B=http://127.0.0.1:8090; curl -sSf -c jar -H "Origin: $B" -H "Content-Type: application/json" -d "{\"username\":\"alice\",\"password\":\"$(cat pass)\"}" $B/auth/login >/dev/null && curl -sSf -b jar -H "Origin: $B" -H "Content-Type: application/json" -d "{}" $B/api/setup/code > code.json'
link=$(S 'cat ~/code.json' | sed -E 's/.*"link":"([^"]*)".*/\1/; s/\\u0026/\&/g')
docker exec -e L="$link" jana-emu bash -c '/sdk/platform-tools/adb shell "am start -a android.intent.action.VIEW -d \"$L\""' >/dev/null
echo "server certificate ends in: $(S 'jana-photos hub -data ~/data/hub fingerprint' | tail -c 9)"
EOS
}

# ui ["adb shell command" ...]: runs each, then lists the screen as "x,y text".
ui() {
    {
        for c in "$@"; do printf 'A shell %q >/dev/null\nsleep 2\n' "$c"; done
        # the old dump goes first: a failed dump (a playing video) must not show the last screen
        echo 'A shell rm -f /sdcard/u.xml; A shell uiautomator dump /sdcard/u.xml >/dev/null 2>&1 || true; A shell cat /sdcard/u.xml 2>/dev/null || true'
    } | host | python3 -I "$HERE/screen.py"
}

shot() { # shot FILE.png: half size
    [ $# = 1 ] || { echo "usage: emu.sh shot FILE.png" >&2; exit 2; }
    echo 'A exec-out screencap -p | docker exec -i jana-server ffmpeg -loglevel error -i - -vf scale=540:-1 -f image2pipe -vcodec png - | base64 -w0' | host | base64 -d > "$1"
    [ -s "$1" ] && echo "$1"
}

# run CMD: a shell command as the server's user; its log is ~/serve.log
run() { printf 'S %q\n' "$*" | host; }

# adb CMD: a command in the phone's shell, with its output
phone_shell() { printf 'A shell %q\n' "$*" | host; }

down() { # removes what this script made, and nothing else
    host <<'EOS'
docker rm -f jana-emu jana-server >/dev/null 2>&1 || true
if mountpoint -q "$D/sdk/avd" 2>/dev/null; then umount "$D/sdk/avd"; fi
if [ -e "$D" ]; then
    [ -f "$D/.jana-emu" ] || { echo "$D has no .jana-emu mark: not removing it" >&2; exit 1; }
    ! mountpoint -q "$D/sdk/avd" 2>/dev/null || { echo "still mounted: not removing $D" >&2; exit 1; }
    [ -f "$D/had-image" ] || docker rmi ubuntu:24.04 >/dev/null 2>&1 || echo "ubuntu:24.04 kept: something else uses it"
    rm -rf --one-file-system "$D"
fi
echo "left of this run: containers=$(docker ps -a --format '{{.Names}}' | grep -cxE 'jana-(server|emu)' || true) folder=$([ -e "$D" ] && echo present || echo gone) mounts=$(grep -c '^jana-avd ' /proc/mounts || true)"
df -h --output=avail "$(dirname "$D")" | tail -1
EOS
}

case ${1:-} in
    preflight) preflight ;;
    up) preflight; build; server; emulator ;;
    phone | down) "$1" ;;
    ui | shot | run) c=$1; shift; "$c" "$@" ;;
    adb) shift; phone_shell "$@" ;;
    *) echo "usage: emu.sh preflight|up|phone|ui|shot|run|adb|down (see SKILL.md)" >&2; exit 2 ;;
esac
