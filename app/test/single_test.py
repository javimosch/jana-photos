#!/usr/bin/env python3
"""The single-machine setup, end to end: setup, index, serve, and the app's transfer
code uploading to it. Dummy files only. The program is killed, the photo disk is taken
away and content is marked for removal.

usage: single_test.py PROGRAM JAVA_CLASSES_DIR
"""
import hashlib, http.cookiejar, json, os, random, shutil, socket, sqlite3, struct, subprocess, sys, tempfile, time
import urllib.error, urllib.request

prog, classes = (os.path.abspath(p) for p in sys.argv[1:3])
tmp = tempfile.mkdtemp(prefix="jptest-")
media, data, phone = (os.path.join(tmp, d) for d in ("photos", "data", "phone"))
db_file, inbox = os.path.join(data, "gallery.db"), os.path.join(data, "inbox")
MARKER, MB = ".jana-media-id", 1 << 20
os.makedirs(os.path.join(media, "alice-camera/2026-11"))
os.makedirs(phone)
log_file = os.path.join(tmp, "serve.log")
log = open(log_file, "w")

def sha_of(body):
    return hashlib.sha256(body).hexdigest()

def jpeg(taken):
    """A dummy JPEG holding only an EXIF date."""
    tiff = b"II*\0" + struct.pack("<I", 8) + struct.pack("<HHHII", 1, 0x8769, 4, 1, 26) + b"\0" * 4
    tiff += struct.pack("<HHHII", 1, 0x9003, 2, 20, 44) + b"\0" * 4 + taken.encode() + b"\0"
    body = b"Exif\0\0" + tiff
    return b"\xff\xd8\xff\xe1" + struct.pack(">H", len(body) + 2) + body + os.urandom(2000) + b"\xff\xd9"

def tree(root):
    """The photo folder without the program's dot files, but with any temporary file left."""
    out = {}
    for d, _, names in os.walk(root):
        for n in names:
            rel = os.path.relpath(os.path.join(d, n), root)
            if rel != MARKER and not rel.startswith(".hub-receipts"):
                out[rel] = sha_of(open(os.path.join(d, n), "rb").read())
    return out

def rows():
    db = sqlite3.connect(f"file:{db_file}?mode=ro", uri=True, timeout=10)
    try:
        return dict(db.execute("SELECT relpath, sha256 FROM files"))
    finally:
        db.close()

# a file already there, under a name an upload will also use: it must never change
OLD = "alice-camera/2026-11/same-name.jpg"
with open(os.path.join(media, OLD), "wb") as f:
    f.write(b"the photo that was here first")
want = {OLD: sha_of(b"the photo that was here first")}

def free_port():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]

web, phones = free_port(), free_port()
server = None

def run(*args, stdin=None, ok=True):
    p = subprocess.run([prog, *args], input=stdin, capture_output=True, text=True, timeout=60)
    assert (p.returncode == 0) == ok, (args, p.returncode, p.stdout, p.stderr)
    return p.stdout + p.stderr

def serve_args():
    return ["serve", "-data", data, "-web", f"127.0.0.1:{web}", "-phones", f"127.0.0.1:{phones}", "-min-free-gb", "1"]

def start():
    global server
    server = subprocess.Popen([prog, *serve_args()], stdout=log, stderr=log)
    for _ in range(200):
        try:
            for port in (web, phones):
                socket.create_connection(("127.0.0.1", port), 0.2).close()
            return
        except OSError:
            assert server.poll() is None, open(log_file).read()
            time.sleep(0.05)
    raise AssertionError("did not start")

def kill():
    server.kill()
    server.wait()

class File:
    def __init__(self, name, body):
        self.name, self.body, self.sha = name, body, sha_of(body)
        self.path = os.path.join(phone, name)
        with open(self.path, "wb") as f:
            f.write(body)

    def send(self):
        st = os.stat(self.path)
        p = subprocess.run(["java", "-cp", classes, "fr.intrane.mediabackup.TransferDriver", f"https://127.0.0.1:{phones}",
                            token, pin, self.path, self.sha, str(st.st_size), str(st.st_mtime_ns // 1_000_000), "0"],
                           capture_output=True, text=True, timeout=120)
        return [l for l in p.stdout.split("\n") if l and not l.startswith(("sent ", "start "))][-1]

def until(what, check, seconds=100):
    end = time.time() + seconds
    while time.time() < end:
        got = check()
        if got:
            return got
        time.sleep(0.5)
    raise AssertionError(f"timed out: {what}\n" + open(log_file).read()[-4000:])

def backed_up(f):
    until(f"{f.name} verified", lambda: f.send() == "STORED")

def inbox_files():
    return [n for _, _, names in os.walk(os.path.join(inbox, "library")) for n in names]

def exact(what):
    """Each expected file once, with one row, nothing extra in the folder."""
    until(what, lambda: rows() == want and tree(media) == want)

try:
    run(*serve_args(), ok=False)  # before setup
    run("setup", "-data", os.path.join(media, "data"), "-media", media, "-user", "alice", stdin="a long password\n", ok=False)
    shutil.rmtree(os.path.join(media, "data"), ignore_errors=True)
    run("setup", "-data", data, "-media", media, "-user", "alice", stdin="a long password\n")
    assert "no database yet" in run(*serve_args(), ok=False)
    run("index", "-media", media, "-db", db_file, "-apply")
    start()
    assert "already serving" in run(*serve_args(), ok=False)
    token = json.loads(run("hub", "-data", os.path.join(data, "hub"), "add", "alice-phone"))["token"]
    pin = run("hub", "-data", os.path.join(data, "hub"), "fingerprint").strip()
    print("ok  setup, index, and one process serving both; a second one is refused")

    shot = File("taken.jpg", jpeg("2019:02:03 04:05:06"))
    assert shot.send() == "PENDING"
    want["alice-camera/2026-11/taken.jpg"] = shot.sha
    exact("first import")
    backed_up(shot)
    until("inbox emptied", lambda: not inbox_files())
    clash = File("same-name.jpg", os.urandom(3 * MB))
    assert clash.send() == "PENDING"
    want[f"alice-camera/2026-11/same-name__{clash.sha[:12]}.jpg"] = clash.sha
    exact("name clash")
    backed_up(clash)
    print("ok  uploads reach the gallery and verify; a taken name is not overwritten; inbox emptied")

    jar = http.cookiejar.CookieJar()
    browser = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))
    base = f"http://127.0.0.1:{web}"
    try:
        urllib.request.urlopen(base + "/api/browse", timeout=10)
        raise AssertionError("open without sign-in")
    except urllib.error.HTTPError as e:
        assert e.code == 401, e.code
    for path in ("/api/search?q=jpg", "/api/stats", f"/api/download/{shot.sha}"):
        try:
            urllib.request.urlopen(base + path, timeout=10)
            raise AssertionError("open without sign-in: " + path)
        except urllib.error.HTTPError as e:
            assert e.code == 401, (path, e.code)
    form = json.dumps({"username": "alice", "password": "a long password"}).encode()
    browser.open(urllib.request.Request(base + "/auth/login", form, {"Origin": base, "Content-Type": "application/json"}),
                 timeout=10).read()
    listed = {f["relpath"]: f.get("date", "") for f in json.load(browser.open(base + "/api/browse?limit=50", timeout=10))["files"]}
    assert set(listed) == set(want) and listed["alice-camera/2026-11/taken.jpg"] == "2019-02-03 04:05:06", listed
    print("ok  signed-in gallery lists them with the photo's own date; without sign-in: refused")

    for n in range(10):
        f = File(f"killed-{n}.jpg", os.urandom(random.randint(1, 2 * MB)))
        assert f.send() == "PENDING"
        want[f"alice-camera/2026-11/{f.name}"] = f.sha
        if n % 2:
            time.sleep(random.uniform(0, 6))  # importing starts within 5 s
            kill()
            start()
    exact("after kills")
    until("inbox emptied after kills", lambda: not inbox_files())
    print("ok  killed 5 times around imports: each file once, one row each, no temporary file left")

    # the disk goes away while an upload waits; an empty folder is left in its place
    waiting = File("unplugged.jpg", os.urandom(MB))
    assert waiting.send() == "PENDING"
    os.rename(media, media + ".away")
    os.mkdir(media)
    time.sleep(12)
    assert os.listdir(media) == [], os.listdir(media)
    refused = File("refused.jpg", os.urandom(1000)).send()
    assert refused == "REFUSED the server's storage is unavailable", refused
    kill()
    assert "not there" in run(*serve_args(), ok=False)
    assert "marker" in run("setup", "-data", data, "-media", media, "-user", "alice", stdin="a long password\n", ok=False)
    assert os.listdir(media) == []
    os.rmdir(media)
    os.rename(media + ".away", media)
    start()
    want["alice-camera/2026-11/unplugged.jpg"] = waiting.sha
    exact("disk back")
    print("ok  photo disk gone: nothing written, uploads refused, no start or new marker; imported once back")

    gone = File("removed.jpg", os.urandom(MB))
    assert gone.send() == "PENDING"
    with sqlite3.connect(os.path.join(data, "hub", "purge.db"), timeout=10) as db:
        db.execute("INSERT INTO purge (sha256, size, name, video, paths, device, at, publish_at) VALUES (?,?,?,0,'[]','alice-phone',0,9999999999)",
                   (gone.sha, len(gone.body), gone.name))
    other = File("kept.jpg", os.urandom(MB))
    assert other.send() == "PENDING"
    want["alice-camera/2026-11/kept.jpg"] = other.sha
    exact("the other upload")
    time.sleep(7)
    assert rows() == want and tree(media) == want
    # the app's upload code has no "removed" outcome (it learns that from its check, before
    # sending): what matters here is that nothing is taken in
    assert gone.send().startswith(("RETRY", "REFUSED"))
    time.sleep(7)
    assert rows() == want and tree(media) == want
    print("ok  content recorded for removal while waiting is never added; others still are")
    print("single_test ok")
finally:
    if server and server.poll() is None:
        kill()
    shutil.rmtree(tmp, ignore_errors=True)
