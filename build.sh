#!/usr/bin/env bash
# Builds build/media-backup.apk with the SDK tools only (no Gradle, no libraries).
set -euo pipefail
cd "$(dirname "$0")"
SDK=${ANDROID_HOME:-$HOME/Android/Sdk}
BT=$SDK/build-tools/34.0.0
JAR=$SDK/platforms/android-34/android.jar
KEY=${JANA_KEYSTORE:-signing.keystore}   # keep it: updates must be signed with the same key
# its password: first line of a mode-600 file kept outside the repo
PASSFILE=${JANA_KEYSTORE_PASSFILE:-$HOME/.config/jana-backups/signing.pass}
[ -s "$PASSFILE" ] || { echo "missing keystore password file: $PASSFILE" >&2; exit 1; }
rm -rf build && mkdir -p build/classes build/dex
$BT/aapt2 compile --dir app/res -o build/res.zip
$BT/aapt2 link -o build/base.apk -I "$JAR" --manifest app/AndroidManifest.xml --java build/gen \
    --min-sdk-version 27 --target-sdk-version 34 --version-code 29 --version-name 0.25.0 build/res.zip
javac -nowarn -encoding UTF-8 -source 11 -target 11 -classpath "$JAR" -d build/classes $(find app/src build/gen -name '*.java')
$BT/d8 --release --min-api 27 --lib "$JAR" --output build/dex $(find build/classes -name '*.class')
(cd build/dex && zip -q ../base.apk classes.dex)
$BT/zipalign -f 4 build/base.apk build/aligned.apk
[ -f "$KEY" ] || { echo "missing $KEY: restore it (a new key cannot update installed apps)" >&2; exit 1; }
$BT/apksigner sign --ks "$KEY" --ks-pass "file:$PASSFILE" --out build/media-backup.apk build/aligned.apk
$BT/apksigner verify build/media-backup.apk
ls -l build/media-backup.apk | awk '{print "build/media-backup.apk " $5 " bytes"}'
