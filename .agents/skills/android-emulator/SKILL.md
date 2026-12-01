---
name: android-emulator
description: Check the jana-photos Android app and single-machine server end to end on a headless Android emulator - pairing, upload, backup status screens. Use after changing app/, hub/ or serve, when a screen or wording changed and needs a visual check, or when asked to test on an emulator or phone simulator.
---

# Headless Android emulator check

Two throwaway containers on a Linux test host: a plain Ubuntu one running
`jana-photos serve`, and one with an Android 11 emulator sharing its network. Nothing is
published; all data is generated. The host has no screen: **to check anything visual,
take a screenshot and look at it yourself** with your image-reading tool.

## Needs
- Here: Go, a JDK (`javac`, `keytool`), the Android SDK that `build.sh` uses, `python3`.
- Test host: Linux, root, Docker, `/dev/kvm`, 7 GB disk and 6 GB memory free. A container
  works if it has nesting and `/dev/kvm`; then also check the physical machine's memory,
  which the container does not show (the emulator uses about 3 GB).
- `JANA_EMU_SH`: a command that runs a script from stdin on the host, as root. Default
  `bash -s` (this machine); for another one `ssh HOST bash -s`. Which host an installation
  uses is its own setting: keep it out of this repository.

Use only a host you have been told you may test on. It may be shared: touch nothing
that `emu.sh` did not make. `up` downloads about 2 GB on the host and accepts the Android
SDK licence terms there; Google's tool prints a usage-data notice. Ask first if the
owner has not agreed to that.

## Run
    E=.agents/skills/android-emulator/emu.sh
    $E preflight          # changes nothing
    $E up                 # builds, then server and emulator; about 10 minutes at most
    $E phone              # app, 4 dummy files, setup link
    $E ui                 # lists the screen as "x,y text"
    $E ui "input tap X Y" # act, then list; also "input keyevent KEYCODE_BACK", "sleep 20"
    $E shot /tmp/x.png    # then read the image
    $E run 'tail ~/serve.log'          # on the server
    $E adb 'ls /sdcard/DCIM/Camera'    # on the phone, with output
    $E down               # always, also after a failure

`up` can outlast a command time limit: run it in the background. If it fails, run `down`.

## The usual path
1. `phone` prints the certificate ending. The app's "Connect this phone?" screen must show
   the same. Tap **Connect**, then **Next: choose photos**.
2. Tick **Whole folder**, then **Upload what is ticked**.
3. Wait, then tap **Check again**. With one disk the end state is "4 of 4 saved on server ·
   one copy". Check: Gallery badges, a photo's details, "Check backup health" (quick and
   thorough), Cleanup.
4. Compare content, phone against server:
   `$E adb 'cd /sdcard/DCIM/Camera && sha256sum *'` and
   `$E run 'cd ~/photos/alice-camera/2026-11 && sha256sum *'`.

Also worth doing when it matters:
- **A failure must look like one:** move a server copy away
  (`$E run 'mv ~/photos/alice-camera/2026-11/FILE ~/away'`) and run the health check again.
- **Interrupted upload:** push a 200 MB random `.mp4`, then
  `$E run 'kill -9 $(pidof jana-photos)'` mid-upload. Restart with
  `$E run 'cd ~ && (setsid jana-photos serve -data data -phone-url https://10.0.2.2:8791 -min-free-gb 1 >>serve.log 2>&1 &)'`.
- **Cleanup rules:** it only suggests months that ended over 30 days ago. Add a file with an
  old date in its name and `touch -t`, or an empty Cleanup screen proves nothing.

## Traps (each cost a failed run)
- **Look before every tap.** A blind tap once opened "Move to Trash?". Coordinates move when
  a screen changes.
- **A playing video breaks the screen text.** Android's dump then fails; an older version
  of this tooling silently showed the previous screen. `ui` now says so and fails: take a
  screenshot.
- Text coordinates are full size; screenshots are half size (double a position you read
  off an image).
- A tap can be lost while a grid redraws: look again before repeating it.
- The emulator needs 7.2 GB free for its data partition and `avdmanager` asks for 10 GB;
  `emu.sh` sets 6 GB on a tmpfs. Do not grow the host's disk for this.
- The app is signed with a key made for the run: it cannot update an installed real app,
  and the real signing key is never needed.

## What it does not prove
Not a real phone or its battery rules, not an upgrade of paired phones, not an install by
someone who only has the docs (the binary is built here and copied in).

Delete screenshots when done, and report what you saw and what you did not.
