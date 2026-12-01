# Install on one machine

One Linux machine, one photo folder, one or more Android phones. You get a web gallery of the
folder, and phones that upload their photos into it.

## Read this first
- **This is early software.** It has been tried with generated files, a clean Ubuntu
  container and an Android 11 emulator. Not yet with a real phone on this single-machine
  setup, nor with a large library.
- **One machine is one copy.** The app says "saved on server · one copy" and does not offer
  to clean up the phone. Do not delete photos from a phone because they were uploaded.
  Keep your own second backup of the photo folder.
- **The server writes into your photo folder.** It only adds files and never overwrites one.
  Back the folder up before the first run.

## What you need
- Linux, and an ordinary user to run it (not root) who can use `sudo` to install packages.
  The commands are for **bash**; the package names are those of Debian and Ubuntu.
- A photo folder on a filesystem with hard links: ext4, btrfs, xfs. Not FAT or exFAT.
- Space for the program's data folder. Uploads wait there before they are moved, and by
  default they are refused when less than 20 GB would stay free (step 6 shows how to change
  that).
- An address your phones can reach and that will not change: a fixed LAN address, or a name
  in a private network (VPN). **Do not put this on the open internet** without knowing what
  you are doing.

Internet access is needed to install and build. The running server and its web pages load
nothing from other sites.

Install the tools. `ffmpeg` (with `ffprobe`) makes video thumbnails and reads video dates; the
rest is for building.

```bash
sudo apt-get update
sudo apt-get install -y ffmpeg curl ca-certificates unzip zip openjdk-17-jdk-headless
```

You also need Go 1.23 or newer. If `go version` does not show that, install it from
<https://go.dev/dl/>. This takes the current release for a 64-bit Intel or AMD machine (it
replaces any Go in `/usr/local/go`; for another processor, pick the file on that page):

```bash
GOV=$(curl -sSf "https://go.dev/VERSION?m=text" | head -n 1)
curl -sSfLo /tmp/go.tar.gz "https://go.dev/dl/$GOV.linux-amd64.tar.gz"
sudo rm -rf /usr/local/go && sudo tar -C /usr/local -xzf /tmp/go.tar.gz
export PATH="$PATH:/usr/local/go/bin"
go version
```

## 1. Build
In the source folder:

```bash
CGO_ENABLED=0 go build -o jana-photos .
./jana-photos version
```

## 2. Choose your folders and address
Set these in your shell; the commands below use them. Use full paths. The data folder must
not be inside the photo folder, nor the other way round.

```bash
PHOTOS="$HOME/photos"          # your existing photo folder
DATA="$HOME/jana-data"         # new: database, accounts, Trash, upload inbox
ADDR=192.168.1.50              # this machine, as your phones reach it
NAME=alice                     # your user name: lower-case letters and digits, up to 16
```

## 3. Set up, once
This creates the data folder and your sign-in, and puts one small file in the photo folder,
`.jana-media-id`. Choose a password of 10 characters or more.

```bash
read -rsp "Password: " PW; echo
printf '%s\n' "$PW" | ./jana-photos setup -data "$DATA" -media "$PHOTOS" -user "$NAME"
unset PW
```

The marker is how the server knows the real photo folder is there. If your photos are on a
separate disk and it is not mounted, the marker is missing and nothing is written.
**Never create it by hand in an empty folder.**

## 4. Index your photos
First a preview. It writes nothing:

```bash
./jana-photos index -media "$PHOTOS" -db "$DATA/gallery.db"
```

Check the lists in the report (`new`, `skipped`), then apply. This reads every file, so a large
library takes a while. It can be stopped and run again.

```bash
./jana-photos index -media "$PHOTOS" -db "$DATA/gallery.db" -apply
```

Every photo and video is shown. (If you would rather have the web gallery hide small images
until you ask for them, add `-hide-small` in step 6.)

Folders you do not want shown: add `-exclude FOLDER` (it is remembered). Dates come from JPEG
and video metadata, or else from file names and `YYYY-MM` folders. HEIC metadata is not read.

Run the same command again after you add files to the folder by hand. Phone uploads do not
need it.

## 5. Build the Android app (once)
The app is not published anywhere: you build it and sign it with your own key. This needs
Google's Android SDK. Its command-line tools must end up in
`$ANDROID_HOME/cmdline-tools/latest/`. The file below is one that works; the newest is on
<https://developer.android.com/studio#command-line-tools-only>.

```bash
export ANDROID_HOME="$HOME/android-sdk"
mkdir -p "$ANDROID_HOME/cmdline-tools"
curl -sSfLo /tmp/cmdline-tools.zip https://dl.google.com/android/repository/commandlinetools-linux-15859902_latest.zip
unzip -q /tmp/cmdline-tools.zip -d "$ANDROID_HOME/cmdline-tools"
mv "$ANDROID_HOME/cmdline-tools/cmdline-tools" "$ANDROID_HOME/cmdline-tools/latest"
```

Install the two packages the build uses. This asks you to accept Google's licence, and the tool
shows Google's own notices about usage data; it may also say `sdkmanager` is deprecated.

```bash
"$ANDROID_HOME/cmdline-tools/latest/bin/sdkmanager" "build-tools;34.0.0" "platforms;android-34"
```

Make your signing key:

```bash
mkdir -p "$HOME/.config/jana-photos" && chmod 700 "$HOME/.config/jana-photos"
KEYS="$HOME/.config/jana-photos"
(umask 077; head -c 24 /dev/urandom | base64 > "$KEYS/signing.pass")
keytool -genkeypair -keystore "$KEYS/signing.keystore" -storepass:file "$KEYS/signing.pass" \
    -keypass:file "$KEYS/signing.pass" -alias jana -keyalg RSA -keysize 3072 -validity 10000 \
    -dname "CN=jana-photos"
```

**Keep both files safe and backed up.** An update signed with another key cannot be installed
over the app: you would have to remove it from each phone and set it up again.

```bash
JANA_KEYSTORE="$KEYS/signing.keystore" JANA_KEYSTORE_PASSFILE="$KEYS/signing.pass" ./build.sh
cp build/media-backup.apk "$DATA/jana-photos.apk"
```

## 6. Start the server
```bash
./jana-photos serve -data "$DATA" -web "$ADDR:8090" -phones "$ADDR:8791" \
    -phone-url "https://$ADDR:8791" -apk "$DATA/jana-photos.apk"
```

It runs until you stop it (Ctrl-C). Open `http://ADDR:8090` (your address) and sign in.

**Less than 20 GB free?** Uploads would be refused. Add `-min-free-gb N` to this command: the
space, in GB, that must stay free (at least 1). Leave the machine enough room to work.

Each service listens only on the address you give it. Without `-web` the web gallery listens
on `127.0.0.1` only. **Without `-phones` the phone service listens on every address** of the
machine.

- Port 8791 is for phones. It is encrypted, and the app accepts only this server's
  certificate.
- Port 8090 is the web gallery. It is **plain HTTP**: your password and photos cross the
  network unencrypted. Use it only on a network you trust or inside a VPN, or leave out
  `-web` (it then listens on this machine only) and put your own HTTPS proxy in front.
  A proxy must keep the `Host` header and set `X-Forwarded-Proto: https`. Behind a proxy,
  the limit on sign-in attempts is shared by all visitors.
- If a firewall is on, allow these ports from your own network only.

## 7. Connect a phone
1. On the phone, open the web gallery, sign in, and open `http://ADDR:8090/setup`.
2. **Download the app** and install it. Android asks for permission to install from your
   browser.
3. Tap **Show setup code**. On the phone itself, tap **Open in Jana Backups**. (From a
   computer's screen, scan the code with the phone's camera.)
4. The app shows the end of the server's certificate. **Connect only if it matches** the
   page.
5. In the app, allow access to files, allow it to run in the background, choose folders,
   and switch uploading on. It uses Wi-Fi only unless you allow mobile data.

An upload is finished when the app says **"saved on server · one copy"**.

More people: signed in as the first user, open `http://ADDR:8090/accounts`. Everyone with an
account sees the whole gallery.

## Keep it running
To start it with the machine, first stop the one you started by hand and copy the program, from
the source folder:

```bash
sudo install -m 755 jana-photos /usr/local/bin/jana-photos
```

Then save this as `/etc/systemd/system/jana-photos.service`. Change
`YOUR-USER`, the paths and the address, and add any option you added in step 6.

```ini
[Unit]
Description=jana-photos
After=network-online.target
Wants=network-online.target
# photos on a separate disk: add a line like  RequiresMountsFor=/mnt/photos

[Service]
User=YOUR-USER
ExecStart=/usr/local/bin/jana-photos serve -data /home/YOUR-USER/jana-data -web 192.168.1.50:8090 -phones 192.168.1.50:8791 -phone-url https://192.168.1.50:8791 -apk /home/YOUR-USER/jana-data/jana-photos.apk
Restart=on-failure
RestartSec=10
NoNewPrivileges=true

[Install]
WantedBy=multi-user.target
```

```text
sudo systemctl daemon-reload
sudo systemctl enable --now jana-photos
journalctl -u jana-photos -f
```

## Back up
Back up your photo folder, and the data folder **with the server stopped** (its databases are
being written while it runs). In the data folder, `inbox/` holds uploads not yet moved,
`thumbs/` can be left out, and `hub/` holds the server's certificate and phone records:
without it, every phone has to be set up again. These backups hold secrets: keep them
private. Restoring from them has not been tested yet.

## Update
Stop the server, build the new version, replace the program and start it again. Back up the
data folder first: going back to an older version is not tested.

## When it does not start or upload
| Message or sign | Meaning |
|---|---|
| `the photo folder is not there, not starting` | The marker is missing: is the disk mounted? |
| `no database yet` | Run `index -apply` (step 4). |
| `already serving this data folder` | It is already running. |
| App: server out of space, or log says `not enough free space` | Free space, or lower `-min-free-gb` knowingly. |
| Phone cannot connect | Check `ADDR`, the firewall, and that the phone is on that network. |
