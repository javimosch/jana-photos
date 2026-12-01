#!/usr/bin/env python3
"""The app's transfer code against a real hub over TLS, with both sides killed.

usage: interrupt_test.py HUB_BINARY JAVA_CLASSES_DIR   (all state in a temp dir)
"""
import hashlib, json, os, random, socket, sqlite3, subprocess, sys, tempfile, threading, time

hub_bin, classes = (os.path.abspath(p) for p in sys.argv[1:3])
tmp = tempfile.mkdtemp(prefix="mbtest-")
data, media, inbox, phone = (os.path.join(tmp, d) for d in ("data", "media", "inbox", "phone"))
staging, library, outbox = (os.path.join(inbox, d) for d in ("staging", "library", "outbox"))
RECEIPTS, MARKERS = ".hub-receipts", (".gallery-media-id",)
for d in (data, media, inbox, phone, os.path.join(media, "old")):
    os.makedirs(d)
gallery = os.path.join(tmp, "gallery.db")      # the live gallery inventory
snapshot = os.path.join(tmp, "snapshot.db")    # the copy the hub reads
own = os.path.join(data, "uploads.db")         # the hub's own inventory
for marker in (os.path.join(inbox, ".inbox-id"), os.path.join(media, ".gallery-media-id")):
    open(marker, "w").close()
with open(os.path.join(media, "old/x.jpg"), "wb") as f:
    f.write(b"already in the gallery")
OLD = {"old/x.jpg": hashlib.sha256(b"already in the gallery").hexdigest()}
with sqlite3.connect(gallery) as db:
    db.execute("CREATE TABLE files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL, sha256 TEXT, scanned_at INTEGER)")
    db.execute("CREATE INDEX idx_sha ON files(sha256)")
    db.execute("INSERT INTO files VALUES ('old/x.jpg', 22, 0, ?, 0)", (OLD["old/x.jpg"],))

def tree(root):
    out = {}
    for d, _, names in os.walk(root):
        for n in names:
            p = os.path.join(d, n)
            out[os.path.relpath(p, root)] = hashlib.sha256(open(p, "rb").read()).hexdigest()
    return out

def rows_of(path):
    """Read as the gallery does: read-only, with no chance to repair anything."""
    db = sqlite3.connect(f"file:{path}?mode=ro", uri=True)
    try:
        return dict(db.execute("SELECT relpath, sha256 FROM files"))
    finally:
        db.close()

def gallery_files():
    """The media without our marker and receipts."""
    return {k: v for k, v in tree(media).items() if k not in MARKERS and not k.startswith(RECEIPTS + "/")}

def writable(root, on):
    for d, _, names in os.walk(root):
        for p in [d] + [os.path.join(d, n) for n in names]:
            os.chmod(p, (os.stat(p).st_mode | 0o200) if on else (os.stat(p).st_mode & ~0o222))

def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]

port = free_port()
hub = None
log = open(os.path.join(tmp, "hub.log"), "w")

def cli(*args):
    return subprocess.check_output([hub_bin, "-data", "data", *args], text=True, cwd=tmp)

def start(uploads=True, prune=False):
    global hub
    args = [hub_bin, "-data", "data", "serve",  # relative path: Unix socket names are short
            "-addr", f"127.0.0.1:{port}", "-inventory", snapshot, "-media", media,
            "-media-marker", os.path.join(media, ".gallery-media-id")]
    if uploads:
        args += ["-inbox", inbox, "-inbox-marker", os.path.join(inbox, ".inbox-id"), "-min-free-gb", "1"]
        if prune:
            args += ["-prune"]
    hub = subprocess.Popen(args, stdout=log, stderr=log, cwd=tmp)
    for _ in range(200):
        try:
            socket.create_connection(("127.0.0.1", port), 0.2).close()
            return
        except OSError:
            assert hub.poll() is None, "hub died"
            time.sleep(0.05)
    raise AssertionError("hub did not start")

def kill():
    hub.kill()  # SIGKILL: no chance to clean up
    hub.wait()

cuts = {"armed": 0, "done": 0}

connections = [0]

def proxy():
    """Raw TCP in front of the hub. While armed, it sometimes drops a connection when
    the hub answers: the chunk is saved but the phone never hears of it."""
    srv = socket.create_server(("127.0.0.1", 0))
    def pump(src, dst, reply, cut):
        try:
            seen = 0
            while chunk := src.recv(65536):
                if reply:
                    seen += 1
                    if cut and seen == cut:
                        cuts["done"] += 1
                        cuts["armed"] -= 1
                        break
                dst.sendall(chunk)
        except OSError:
            pass
        for s in (src, dst):
            try: s.shutdown(socket.SHUT_RDWR)
            except OSError: pass
    def accept():
        while True:
            client = srv.accept()[0]
            connections[0] += 1
            try: server = socket.create_connection(("127.0.0.1", port))
            except OSError:
                client.close()
                continue
            # the app reuses connections: cut after a random reply (the first reads are the TLS handshake)
            cut = random.randint(3, 7) if cuts["armed"] > 0 else 0
            threading.Thread(target=pump, args=(client, server, False, False), daemon=True).start()
            threading.Thread(target=pump, args=(server, client, True, cut), daemon=True).start()
    threading.Thread(target=accept, daemon=True).start()
    return srv.getsockname()[1]

class Phone:
    def __init__(self, name, size):
        self.path = os.path.join(phone, name)
        with open(self.path, "wb") as f:
            f.write(os.urandom(size))
        self.hashed()

    def hashed(self):
        st = os.stat(self.path)
        self.size, self.mtime = st.st_size, st.st_mtime_ns // 1_000_000
        self.sha = hashlib.sha256(open(self.path, "rb").read()).hexdigest()

    def attempt(self, via, delay=0):
        return subprocess.Popen(["java", "-cp", classes, "fr.intrane.mediabackup.TransferDriver", f"https://127.0.0.1:{via}",
                                 token, pin, self.path, self.sha, str(self.size), str(self.mtime), str(delay)],
                                stdout=subprocess.PIPE, text=True)

starts = {}  # where each last run was told the file already stood

def run(p, via):
    out = p.attempt(via).communicate(timeout=120)[0].split("\n")
    starts[p.path] = next((int(l[6:]) for l in out if l.startswith("start ")), None)
    return ([l for l in out if l and not l.startswith(("sent ", "start "))][-1],
            sum(int(l[5:]) for l in out if l.startswith("sent ")))

def read_until_sent(proc, chunks):
    n = 0
    for line in proc.stdout:
        n += line.startswith("sent ")
        if n >= chunks:
            return
    raise AssertionError("transfer ended before it could be interrupted")

def published():
    return sorted(tree(library))

def check(expected):
    """expected: {relpath: sha}. Exactly these files and rows, nothing left in staging."""
    assert published() == sorted(expected), published()
    assert rows_of(own) == expected, rows_of(own)
    assert tree(library) == expected
    listed = {json.load(open(os.path.join(outbox, f)))["rel"] for f in os.listdir(outbox)}
    assert listed == set(expected), listed
    assert os.listdir(staging) == [], os.listdir(staging)

MB = 1 << 20
stored = {}
try:
    cli("snapshot", gallery, snapshot)
    gallery_bytes = open(gallery, "rb").read()
    writable(media, False)  # the hub gets no write access to the gallery at all
    os.chmod(gallery, 0o400)
    start()
    token = json.loads(cli("add", "alice-phone"))["token"]
    pin = cli("fingerprint").strip()
    via = proxy()

    a = Phone("phone-killed.mp4", 12 * MB)
    for chunks in (2, 5, 3):
        p = a.attempt(via, delay=200)
        read_until_sent(p, chunks)
        p.kill(); p.wait()
        assert published() == []
    result, sent = run(a, via)
    assert result == "PENDING" and sent < a.size - 8 * 512 * 1024 + MB, (result, sent)
    # what the app's progress line starts from after resuming
    assert starts[a.path] > 0 and starts[a.path] + sent == a.size, (starts[a.path], sent, a.size)
    stored["alice-camera/2026-11/phone-killed.mp4"] = a.sha
    check(stored)
    print(f"ok  app killed 3 times: resumed, last run sent {sent/MB:.1f} of 12 MB")

    b = Phone("hub-killed.mp4", 12 * MB)
    for chunks in (3, 4, 2):
        p = b.attempt(via, delay=200)
        read_until_sent(p, chunks)
        kill()
        assert p.communicate(timeout=60)[0].strip().split("\n")[-1].startswith("RETRY")
        assert len(published()) == 1
        start()
    result, sent = run(b, via)
    assert result == "PENDING" and sent < b.size - 8 * 512 * 1024 + MB, (result, sent)
    stored["alice-camera/2026-11/hub-killed.mp4"] = b.sha
    check(stored)
    print(f"ok  hub killed 3 times: resumed, last run sent {sent/MB:.1f} of 12 MB")

    before = connections[0]
    reuse = Phone("one-connection.jpg", 6 * MB)
    assert run(reuse, via)[0] == "PENDING" and connections[0] - before <= 2, connections[0] - before
    stored["alice-camera/2026-11/one-connection.jpg"] = reuse.sha
    check(stored)
    print(f"ok  13 requests used {connections[0] - before} connection(s)")

    c = Phone("lost-replies.jpg", 6 * MB)
    cuts["armed"] = 8
    outcomes = []
    for _ in range(60):
        outcomes.append(run(c, via)[0])
        if outcomes[-1] == "PENDING":
            break
    cuts["armed"] = 0
    assert outcomes[-1] == "PENDING" and cuts["done"] > 0, outcomes
    stored["alice-camera/2026-11/lost-replies.jpg"] = c.sha
    check(stored)
    print(f"ok  {cuts['done']} replies dropped by the network: {len(outcomes)} attempts, one copy")

    # kill the hub at arbitrary moments, including around publication
    for n in range(12):
        f = Phone(f"random-{n}.jpg", random.randint(1, 3 * MB))
        p = f.attempt(via, delay=5)
        time.sleep(random.uniform(0.15, 0.7))
        kill(); p.communicate(timeout=60); start()
        for _ in range(5):
            result = run(f, via)[0]
            if result != "WAIT":
                break
            time.sleep(0.5)
        assert result == "PENDING", result
        stored[f"alice-camera/2026-11/random-{n}.jpg"] = f.sha
        check(stored)
    print("ok  hub killed at random moments during 12 uploads: one copy and one row each")

    d = Phone("edited.jpg", 8 * MB)
    p = d.attempt(via, delay=300)
    read_until_sent(p, 3)
    with open(d.path, "ab") as fh:
        fh.write(b"edited")
    assert p.communicate(timeout=60)[0].strip().split("\n")[-1] == "CHANGED"
    assert published() == sorted(stored)
    d.hashed()
    assert run(d, via)[0] == "PENDING"
    stored["alice-camera/2026-11/edited.jpg"] = d.sha
    assert published() == sorted(stored)
    left = os.listdir(staging)
    assert len(left) == 2, left  # the old version's partial file waits for expiry
    for f in left:
        os.utime(os.path.join(staging, f), (time.time() - 8 * 86400,) * 2)
    kill(); start(); time.sleep(0.5)
    check(stored)
    print("ok  file edited mid-upload: old bytes never published, partial expired")

    # a writer killed in the middle of a transaction leaves a journal that only a writer can roll back
    kill()
    writer = subprocess.Popen([sys.executable, "-I", "-c", """
import sqlite3, sys, time
db = sqlite3.connect(sys.argv[1], isolation_level=None)
db.execute('PRAGMA cache_size=1'); db.execute('BEGIN IMMEDIATE')
for i in range(3000): db.execute('INSERT INTO files VALUES (?,1,0,NULL,0)', ('half-written/%d' % i + 'x' * 200,))
print('ready', flush=True); time.sleep(60)""", own], stdout=subprocess.PIPE, text=True)
    assert writer.stdout.readline().strip() == "ready"
    writer.kill(); writer.wait()
    assert os.path.exists(own + "-journal"), "no hot journal: the test proves nothing"
    try:
        rows_of(own)
        raise AssertionError("a read-only reader was expected to fail")
    except sqlite3.OperationalError as err:
        print(f"ok  after a killed writer, read-only readers fail ({err})")
    start()
    check(stored)
    print("ok  the restarted hub rolled the journal back")

    kill(); start(uploads=False)
    e = Phone("disabled.jpg", MB)
    assert run(e, via)[0].startswith("REFUSED")
    kill(); start()
    good, pin = pin, "0" * 64
    result, sent = run(e, via)
    assert result.startswith("RETRY") and sent == 0, result
    check(stored)
    pin = good
    print("ok  uploads disabled, or wrong certificate: nothing sent or stored")

    # ---- the gallery was never touched by any of the above
    assert open(gallery, "rb").read() == gallery_bytes and gallery_files() == OLD
    assert not os.path.exists(os.path.join(media, RECEIPTS))
    assert not os.path.exists(gallery + "-journal")
    print("ok  all of that left the gallery byte for byte unchanged (and it was read-only)")
    writable(media, True)
    os.chmod(gallery, 0o600)

    # ---- many more inbox files, then kill place and register over and over
    kill()
    os.makedirs(os.path.join(library, "alice-camera/2026-10"))
    with sqlite3.connect(own) as db:
        for n in range(400):
            body = os.urandom(random.randint(1, 60_000))
            rel = f"alice-camera/2026-10/bulk-{n:03}.jpg"
            with open(os.path.join(library, rel), "wb") as f:
                f.write(body)
            sha = hashlib.sha256(body).hexdigest()
            stored[rel] = sha
            db.execute("INSERT INTO files VALUES (?,?,0,?,0)", (rel, len(body), sha))
            with open(os.path.join(outbox, f"{sha}-{len(body)}.json"), "w") as f:
                json.dump({"rel": rel, "size": len(body), "mtime": 0, "sha256": sha}, f)
    want = dict(OLD, **stored)
    state = os.path.join(tmp, "placestate")
    backup = os.path.join(tmp, "gallery-backup.db")
    mm = os.path.join(media, ".gallery-media-id")
    place = [hub_bin, "place", "-base", tmp, "-inbox", "inbox", "-media", media, "-state", state,
             "-inbox-marker", os.path.join(inbox, ".inbox-id"), "-media-marker", mm, "-labels", "alice-camera",
             "-min-free-gb", "1", "-daily-files", "100000"]
    register = [hub_bin, "register", "-gallery", gallery, "-media", media, "-media-marker", mm]
    inbox_before = (tree(library), tree(outbox))

    def killing(args, check_after_kill):
        """Run args, killing it at ever later points, until a run gets to the end."""
        kills, window = 0, 0.02
        while True:
            p = subprocess.Popen(args, stdout=subprocess.DEVNULL, stderr=log)
            try:
                code = p.wait(timeout=random.uniform(0.3, 1) * window)
            except subprocess.TimeoutExpired:
                p.kill(); p.wait()
                kills += 1
                window *= 1.12
                check_after_kill()
                continue
            assert code == 0, code
            assert kills > 5, kills
            return kills

    dry = json.loads(subprocess.check_output(place, text=True))
    assert len(dry["pending"]) == len(stored) and gallery_files() == OLD and not os.path.exists(state)
    print(f"ok  place dry run lists {len(stored)} files and writes nothing")

    def receipts_are_true():
        d = os.path.join(media, RECEIPTS)
        for name in (os.listdir(d) if os.path.isdir(d) else []):
            if name.startswith("."):
                continue
            r = json.load(open(os.path.join(d, name)))  # never half written
            assert hashlib.sha256(open(os.path.join(media, r["rel"]), "rb").read()).hexdigest() == r["sha256"], r
        for rel, sha in gallery_files().items():  # a visible name is always the whole file
            assert os.path.basename(rel).startswith(".place-") or want[rel] == sha, rel
        assert rows_of(gallery) == OLD, "place must never write the database"

    n = killing(place + ["-apply"], receipts_are_true)
    receipts_are_true()
    assert gallery_files() == want and (tree(library), tree(outbox)) == inbox_before
    assert len(os.listdir(os.path.join(media, RECEIPTS))) == len(stored)
    for rel in stored:
        assert not os.path.samefile(os.path.join(library, rel), os.path.join(media, rel)), "hard link"
    print(f"ok  place killed {n} times: exactly one copy and receipt each, inbox untouched, no links")

    def consistent():
        """After any kill: once recovered, readers work and no row lacks its exact file."""
        cli("recover", gallery)
        for rel, sha in rows_of(gallery).items():
            assert want[rel] == sha == hashlib.sha256(open(os.path.join(media, rel), "rb").read()).hexdigest(), rel

    media_before = tree(media)
    writable(media, False)  # gallery host mounts it read-only
    n = killing(register + ["-apply", "-backup", backup], consistent)
    assert rows_of(gallery) == want, "not exactly one row each"
    assert tree(media) == media_before
    again = json.loads(subprocess.check_output(register + ["-apply", "-backup", backup], text=True, stderr=log))
    assert again["alreadyRegistered"] == len(stored) and "added" not in again, again
    writable(media, True)
    print(f"ok  register killed {n} times with the media read-only: one row each, media unchanged")

    # register is a writer to the gallery: killed mid-transaction, `recover` repairs it
    writer = subprocess.Popen([sys.executable, "-I", "-c", """
import sqlite3, sys, time
db = sqlite3.connect(sys.argv[1], isolation_level=None)
db.execute('PRAGMA cache_size=1'); db.execute('BEGIN IMMEDIATE')
for i in range(3000): db.execute('INSERT INTO files VALUES (?,1,0,NULL,0)', ('half-written/%d' % i + 'x' * 200,))
print('ready', flush=True); time.sleep(60)""", gallery], stdout=subprocess.PIPE, text=True)
    assert writer.stdout.readline().strip() == "ready"
    writer.kill(); writer.wait()
    try:
        rows_of(gallery)
        raise AssertionError("expected the gallery's read-only access to fail")
    except sqlite3.OperationalError:
        pass
    cli("recover", gallery)
    assert rows_of(gallery) == want
    print("ok  `recover` restores the gallery's read-only access after a killed writer")

    # ---- the hub sees the import through a new snapshot, then may drop its own copies
    cli("snapshot", gallery, snapshot)
    start(prune=True)
    for _ in range(1200):  # hundreds of files are reread and synced: slow on a busy disk
        if not any(names for _, _, names in os.walk(library)):  # names only: files are being removed
            break
        time.sleep(0.1)
    assert tree(library) == {} and rows_of(own) == {} and gallery_files() == want and os.listdir(outbox) == []
    result = run(a, via)[0]
    for _ in range(20):
        if result != "WAIT":
            break
        time.sleep(0.3)
        result = run(a, via)[0]
    assert result == "STORED" and tree(library) == {}, result
    print("ok  after a new snapshot, pruning empties the inbox and the phone sees it as backed up")
    print("interrupt_test ok")
finally:
    if hub and hub.poll() is None:
        kill()
    log.close()
    if os.path.exists(media): writable(media, True)
    if sys.exc_info()[0]:
        print("state kept for inspection:", tmp)
    else:
        import shutil
        shutil.rmtree(tmp)
