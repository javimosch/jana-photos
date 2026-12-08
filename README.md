<p align="center"><img src="docs/icon.svg" width="112" alt="jana-photos icon: a photo with a check mark"></p>

# jana-photos (working name)

[Website](https://javimosch.github.io/jana-photos/) · [Install guide](docs/INSTALL.md)

A self-hosted Google Photos alternative: a web gallery, an Android app that backs a phone
up to it, and the service between them, in one program.

**Early software.** To try it on one machine, follow [docs/INSTALL.md](docs/INSTALL.md). It has
been tried with generated files and an Android emulator, not yet with a real phone on that
setup, nor with a large library. One machine is one copy: keep your own backups, and do not
delete photos from a phone because they were uploaded. It is built for a private network:
do not put it on the open internet without knowing what you are doing.

**No app file (APK) is published.** For now you build the Android app yourself and sign it
with your own key ([step 5](docs/INSTALL.md)). The web gallery works without it.

<p align="center">
<img src="docs/screens/gallery.png" width="200" alt="Android app: the phone's photos by month, each with its backup badge">
<img src="docs/screens/detail.png" width="200" alt="Android app: one photo and where it is saved">
<img src="docs/screens/settings.png" width="200" alt="Android app: backup status and what to back up">
<img src="docs/screens/connect.png" width="200" alt="Android app: connecting the phone to a gallery server">
</p>
<p align="center"><sub>The Android app on an emulator, with generated images.</sub></p>

<p align="center">
<img src="docs/screens/web-gallery.jpg" width="420" alt="Web gallery: photos by month with folder, month and device filters">
<img src="docs/screens/web-photo.jpg" width="420" alt="Web gallery: one photo opened full size">
<img src="docs/screens/web-setup.png" width="420" alt="Web page to set up a phone: download the app, then scan a one-time code">
</p>
<p align="center"><sub>The web gallery, with generated images.</sub></p>

| Folder | What |
|---|---|
| `gallery/` | web gallery (Go + embedded UI), MIT, from media-gallery-go; Python helpers in `scripts/` |
| `hub/` | phone connection, uploads, backup checks, Trash and removal records (Go) |
| `app/` | Android app (plain Java, no Gradle). The app ID stays `fr.intrane.mediabackup` |

## Single machine
Needs Linux, `ffmpeg` (with `ffprobe`), and a photo folder on a filesystem with hard links
(not FAT or exFAT).

    CGO_ENABLED=0 go build -o jana-photos .
    ./jana-photos setup -data DATA -media PHOTOS -user NAME   # once; password on stdin
    ./jana-photos index -media PHOTOS -db DATA/gallery.db          # preview
    ./jana-photos index -media PHOTOS -db DATA/gallery.db -apply
    ./jana-photos serve -data DATA -web ADDR:8090 -phone-url https://ADDR:8791

- `serve` is the web gallery and the phone service in one process. It **writes the photo
  folder**: finished uploads are added as new files, never overwriting one.
- Sign-in is always required, from this machine too. The web page is plain HTTP and listens
  on 127.0.0.1 unless `-web` says otherwise: use a private network or an HTTPS proxy.
- `setup` puts the marker `.jana-media-id` in the photo folder. Without it `serve` does not
  start and adds nothing, so an unmounted disk is not mistaken for an empty library. Never
  create the marker by hand in an empty folder.
- Uploads wait in `DATA/inbox` until imported, so DATA needs room for them. Keep 20 GB free
  or set `-min-free-gb`.
- Removing from every disk is not part of this setup. Content already recorded for removal is
  never taken in.
- Without `-phone-url`, add a phone with `jana-photos hub -data DATA/hub add NAME-phone`.

## Split setup
When the serving processes must not be able to write the photos: `jana-photos start` and
`jana-photos hub serve` (without `-import`), with `hub place` and `hub register` run by
separate jobs.

**Warning:** unlike `serve`, `start -auth-file` lets requests that come **directly from the same
machine** in **without sign-in** (it recognises a proxy only by its forwarding headers). A local
reverse proxy or tunnel that adds none, such as nginx with a bare `proxy_pass`, would open the
whole library to its visitors. Make your proxy send `X-Forwarded-For`, and check from outside
that requests without sign-in are refused. This setup also has no install guide yet.

## Development

    ./test.sh                      # all tests (Python drives some black-box tests)
    JANA_KEYSTORE=FILE JANA_KEYSTORE_PASSFILE=FILE ./build.sh   # Android APK, your own key

The app and server on a headless Android emulator, including screenshots:
`.agents/skills/android-emulator/` (also found by agents through `.claude/skills`).

## License
MIT, see [LICENSE](LICENSE). The web libraries in `gallery/ui/vendor/` keep their own licences.

## Rules
- Generic code only: no names of people, machines, disks or folders of any one installation.
  Those are settings, and settings live outside this repo. Tests use alice, bob, `attic`, `spare`.
- New commands follow https://cli-specs.intrane.fr/.

## Open
- The Faces page is listed even when face data is off.
- With one disk the app says "saved on server · one copy", not "backed up", and cleanup never
  suggests such files. "Check backup health" says the same when the server is the only disk. Seen on an
  Android 11 emulator, not on a real phone.
- `index` reads capture date and camera from JPEG and video only. HEIC, PNG, WebP, GIF, BMP
  and TIFF get a date only from their filename or a `YYYY-MM` folder. Video needs `ffprobe`.
- `index` follows cli-specs for errors and exit codes only; no `guide` or `help-json` yet.
- Not brought over yet: replica copying, removal from other disks, systemd units and their test.
