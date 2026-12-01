#!/usr/bin/env python3
"""A disk that is absent, or vanishes mid-write, for real.

usage: unshare -rm /usr/bin/python3 -I mount_test.py HUB_BINARY

Runs in a private mount namespace (no root). A tmpfs is the disk; it is bind-mounted
at "gallery". Unmounting it leaves what a failed mount leaves: an ordinary directory on
another filesystem. Nothing may ever be written there. Not covered: ntfs-3g, a dead
FUSE daemon, real I/O errors.
"""
import hashlib, http.client, json, os, shutil, socket, sqlite3, ssl, subprocess, sys, tempfile, time
from urllib.parse import urlencode

hub_bin = os.path.abspath(sys.argv[1])
tmp = tempfile.mkdtemp(prefix="mbmount-")
disk, point = os.path.join(tmp, "disk"), os.path.join(tmp, "gallery")
os.makedirs(disk); os.makedirs(point)
inbox, media = point + "/disk host-data/media-hub", point + "/media-backups"
gallery = tmp + "/gallery.db"  # like gallery host's: not on the disk
state = tmp + "/placestate"
mounted = False

def sh(*a):
    subprocess.check_call(a)

def attach():
    global mounted
    sh("mount", "--bind", disk, point); mounted = True

def detach():
    global mounted
    sh("umount", "-l", point); mounted = False  # lazy: even with files open

def underneath():
    """Everything on the other filesystem, at the mount point. Must stay empty."""
    assert not mounted
    return [os.path.join(d, n) for d, dirs, files in os.walk(point) for n in dirs + files]

def on_disk(sub):
    root = os.path.join(disk, sub)
    return sorted(os.path.relpath(os.path.join(d, f), root) for d, _, fs in os.walk(root) for f in fs if not f.startswith(".i"))

with socket.socket() as s:
    s.bind(("127.0.0.1", 0)); port = s.getsockname()[1]
log = open(tmp + "/hub.log", "w")
hub = None

def start_hub():
    global hub
    hub = subprocess.Popen([hub_bin, "-data", "data", "serve", "-addr", f"127.0.0.1:{port}", "-inventory", gallery,
        "-media", media, "-media-marker", media + "/.gallery-media-id", "-inbox", inbox, "-inbox-marker", inbox + "/.inbox-id",
        "-min-free-gb", "1"], stdout=log, stderr=log, cwd=tmp)
    for _ in range(200):
        try:
            socket.create_connection(("127.0.0.1", port), 0.2).close(); return
        except OSError:
            assert hub.poll() is None, "hub died"
            time.sleep(0.05)
    raise AssertionError("hub did not start")

def request(method, path, body=None):
    c = http.client.HTTPSConnection("127.0.0.1", port, context=ssl._create_unverified_context(), timeout=30)
    c.request(method, path, body, {"Authorization": "Bearer " + token})
    r = c.getresponse()
    out = r.read().decode()
    c.close()
    return r.status, out

def upload(body, name, offset=None, chunk=None):
    q = {"sha256": hashlib.sha256(body).hexdigest(), "size": len(body), "mtime": 0, "ns": "alice-camera", "month": "2026-11", "name": name}
    if offset is not None:
        q["offset"] = offset
    return request("PUT" if chunk else "GET", "/v1/upload?" + urlencode(q), chunk)

def check(body):
    return request("POST", "/v1/check", json.dumps({"files": [{"sha256": hashlib.sha256(body).hexdigest(), "size": len(body)}]}))

def place(*extra):
    return [hub_bin, "place", "-base", point, "-inbox", "disk host-data/media-hub", "-media", media, "-state", state,
            "-inbox-marker", inbox + "/.inbox-id", "-media-marker", media + "/.gallery-media-id", "-mountpoint", point,
            "-labels", "alice-camera", "-min-free-gb", "1", *extra]

def register():
    return [hub_bin, "register", "-gallery", gallery, "-media", media, "-media-marker", media + "/.gallery-media-id",
            "-mountpoint", point, "-backup", tmp + "/backup.db", "-apply"]

def run(args):
    return subprocess.run(args, capture_output=True, text=True, timeout=120)

try:
    sh("mount", "-t", "tmpfs", "-o", "size=1900m", "disk", disk)
    for d, marker in (("disk host-data/media-hub", ".inbox-id"), ("media-backups", ".gallery-media-id")):
        os.makedirs(os.path.join(disk, d))
        open(os.path.join(disk, d, marker), "w").close()
    with sqlite3.connect(gallery) as db:
        db.execute("CREATE TABLE files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL, sha256 TEXT, scanned_at INTEGER)")

    # 1. the disk never mounted
    start_hub()
    token = json.loads(subprocess.check_output([hub_bin, "-data", "data", "add", "alice-phone"], cwd=tmp))["token"]
    body = os.urandom(3 << 20)
    for status, out in (upload(body, "a.mp4"), upload(body, "a.mp4", 0, body[:1 << 19]), check(body)):
        assert status == 503 and "storage unavailable" in out, (status, out)
    assert run(place("-apply")).returncode == 75 and run(register()).returncode == 75
    assert underneath() == [] and not os.path.exists(state) and hub.poll() is None
    print("ok  never mounted: hub up and answering 503, place and register exit 75, nothing written")

    # 2. it appears: no restart needed
    attach()
    status, out = upload(body, "a.mp4", 0, body[:1 << 19])
    assert status == 200 and json.loads(out) == {"state": "send", "offset": 1 << 19}, (status, out)
    print("ok  mounted later: the running hub starts accepting uploads")

    # 3. it vanishes in the middle of an upload
    detach()
    for status, out in (upload(body, "a.mp4"), upload(body, "a.mp4", 1 << 19, body[1 << 19:1 << 20]), check(body)):
        assert status == 503, (status, out)
    assert underneath() == [] and hub.poll() is None
    # even a look-alike directory tree without markers is not the disk
    os.makedirs(inbox); os.makedirs(media)
    assert upload(body, "a.mp4", 0, body[:1000])[0] == 503 and run(place("-apply")).returncode == 75
    assert sorted(underneath()) == sorted([point + "/disk host-data", inbox, media])
    shutil.rmtree(point + "/disk host-data"); shutil.rmtree(media)
    hub.kill(); hub.wait(); start_hub()  # a restart during the outage
    assert upload(body, "a.mp4")[0] == 503 and underneath() == []
    attach()
    assert json.loads(upload(body, "a.mp4")[1]) == {"state": "send", "offset": 1 << 19}
    off = 1 << 19
    while off < len(body):
        status, out = upload(body, "a.mp4", off, body[off:off + (1 << 19)])
        assert status == 200, out
        off += 1 << 19
    assert json.loads(out)["state"] == "pending" and on_disk("disk host-data/media-hub/library") == ["alice-camera/2026-11/a.mp4"]
    print("ok  unmounted mid-upload (hub restarted meanwhile): resumed at the confirmed offset")

    # 4. it vanishes while disk host is copying
    big = os.urandom(300 << 20)
    sha = hashlib.sha256(big).hexdigest()
    with open(os.path.join(disk, "disk host-data/media-hub/library/alice-camera/2026-11/big.mp4"), "wb") as f:
        f.write(big)
    with open(os.path.join(disk, f"disk host-data/media-hub/outbox/{sha}-{len(big)}.json"), "w") as f:
        json.dump({"rel": "alice-camera/2026-11/big.mp4", "size": len(big), "mtime": 0, "sha256": sha}, f)
    p = subprocess.Popen(place("-apply"), stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
    month = os.path.join(disk, "media-backups/alice-camera/2026-11")
    caught = False
    while p.poll() is None:
        if os.path.isdir(month) and any(n.startswith(".place-") and os.path.getsize(os.path.join(month, n)) > 0 for n in os.listdir(month)):
            detach(); caught = True
            break
    out, err = p.communicate(timeout=120)
    assert caught, "the copy finished before it could be interrupted"
    assert p.returncode == 75, (p.returncode, out, err)
    assert underneath() == []
    assert not os.path.exists(os.path.join(month, "big.mp4")), "published after the disk had gone"
    assert not os.path.exists(os.path.join(disk, f"media-backups/.hub-receipts/{sha}-{len(big)}.json"))
    attach()
    r = run(place("-apply"))
    assert r.returncode == 0, r.stdout + r.stderr
    placed = [n for n in os.listdir(month)]
    assert sorted(placed) == ["a.mp4", "big.mp4"], placed
    assert hashlib.sha256(open(month + "/big.mp4", "rb").read()).hexdigest() == sha
    print("ok  unmounted mid-copy: place exit 75, nothing published or written underneath; rerun completes")

    # 5. register: absent disk leaves the database alone; read-only media works
    detach()
    before = open(gallery, "rb").read()
    assert run(register()).returncode == 75 and open(gallery, "rb").read() == before and underneath() == []
    attach()
    sh("mount", "-o", "remount,bind,ro", point)
    r = run(register())
    assert r.returncode == 0 and len(json.loads(r.stdout)["added"]) == 2, r.stdout + r.stderr
    print("ok  register: exit 75 and database untouched without the disk; works on a read-only mount")
    print("mount_test ok")
finally:
    if hub and hub.poll() is None:
        hub.kill(); hub.wait()
    log.close()
    if mounted:
        subprocess.call(["umount", "-l", point])
    subprocess.call(["umount", "-l", disk])
    if sys.exc_info()[0]:
        print(open(tmp + "/hub.log").read()[-1500:])
    shutil.rmtree(tmp, ignore_errors=True)
