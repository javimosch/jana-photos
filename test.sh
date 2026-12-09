#!/usr/bin/env bash
# Everything that runs without a phone: hub tests, the app rules that do not need
# Android, and the app's transfer code against a real hub, and against "serve", while both are killed.
set -euo pipefail
cd "$(dirname "$0")"
go vet ./...
go test -race -count=1 ./hub
# TestStartServer listens on a fixed port and does not return by itself
go test -count=1 -skip TestStartServer ./gallery
out=$(mktemp -d); trap 'rm -rf "$out"' EXIT
src=app/src/fr/intrane/mediabackup
javac -nowarn -encoding UTF-8 -d "$out" $src/{Core,Selection,Cleanup,FavoriteLog,SetupLink,LiveCheck,Cloud,Playback,Purge,Once,Transfer,Tls}.java app/test/*.java
java -cp "$out" fr.intrane.mediabackup.CoreTest
# the screens and rules must have no way to delete, move or write a file themselves:
# phone files are deleted in one class only (Purge), and only the Trash screen calls it;
# cleanup moves files to Android's Trash in one class only (PhoneTrash), called by HomeActivity
if grep -nE 'createTrashRequest|createDeleteRequest' $(ls app/src/fr/intrane/mediabackup/*.java | grep -v '/PhoneTrash\.java$'); then
    echo "FAIL: only PhoneTrash may ask Android to trash files"; exit 1
fi
if grep -nE 'PhoneTrash\.(plan|ask)' $(ls app/src/fr/intrane/mediabackup/*.java | grep -vE '/(PhoneTrash|HomeActivity)\.java$'); then
    echo "FAIL: only HomeActivity and PhoneTrashActivity may use PhoneTrash"; exit 1
fi
if grep -nE 'Purge\.erase|eraseIfSame' $(ls app/src/fr/intrane/mediabackup/*.java | grep -vE '/(Purge|CloudTab)\.java$'); then
    echo "FAIL: only CloudTab may ask Purge to delete"; exit 1
fi
if grep -nE '\.delete(OnExit|IfExists)?\(|\.renameTo\(|Files\.(move|write)|FileOutputStream|FileWriter|RandomAccessFile|ContentResolver|createDeleteRequest|createTrashRequest|Runtime\.getRuntime\(\)\.exec|ProcessBuilder' \
        "$src"/{HomeActivity,Cleanup,Favorites,FavoriteLog,Thumbs,UploadChoice,MainActivity,LiveCheck,CheckDialog,Cloud,CloudTab,CloudViewer,CloudThumbs,Playback,PlayerBar,PurgeConsent}.java; then
    echo "FAILED: the screens must not change files"; exit 1
fi
echo "ok  no file-changing call in the screens or cleanup rules"
java -cp "$out" fr.intrane.mediabackup.OnceTest
CGO_ENABLED=0 go build -trimpath -o "$out/jana-photos" .
# the black-box tests drive the hub; exec keeps the process they kill the hub itself
printf '#!/bin/sh\nexec "%s" hub "$@"\n' "$out/jana-photos" > "$out/hub"; chmod +x "$out/hub"
# /usr/bin/python3: a local build of python3 may lack sqlite3
/usr/bin/python3 -I app/test/interrupt_test.py "$out/hub" "$out"
/usr/bin/python3 -I app/test/single_test.py "$out/jana-photos" "$out"
# a disk that is missing or vanishes, with real mounts in a private namespace
if unshare -rm true 2>/dev/null; then
    unshare -rm /usr/bin/python3 -I app/test/mount_test.py "$out/hub"
else
    echo "SKIPPED mount_test: no unprivileged mount namespaces"
fi
