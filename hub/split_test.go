package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// uploaded returns a rig whose hub has received these files (name -> content).
func uploaded(t *testing.T, gallery, rows, uploads map[string]string) *rig {
	r := newRig(t, gallery, rows)
	for name, body := range uploads {
		r.want(spec(body, name), 0, body, upPending, 0)
	}
	if r.gallery() != r.before {
		t.Fatal("uploading changed the gallery")
	}
	r.before = "" // from here on place and register may change it
	return r
}

func (r *rig) placeCfg(state string) PlaceConfig {
	return PlaceConfig{Base: filepath.Dir(r.inbox), Inbox: filepath.Base(r.inbox), Media: r.media, State: state,
		InboxGuard: Guard{Marker: r.marker}, MediaGuard: Guard{Marker: r.mediaMarker}, Labels: []string{"alice-camera"},
		MaxFile: 1000, DailyBytes: 10000, DailyFiles: 100, Apply: true}
}

func (r *rig) regCfg() RegisterConfig {
	return RegisterConfig{Gallery: r.galleryDB, Media: r.media, MediaGuard: Guard{Marker: r.mediaMarker},
		Backup: r.own + ".gallery-backup", Apply: true}
}

func place(t *testing.T, c PlaceConfig) PlaceReport {
	t.Helper()
	rep, err := Place(context.Background(), c)
	if err != nil {
		t.Fatalf("%+v %v", rep, err)
	}
	return rep
}

func register(t *testing.T, c RegisterConfig) RegisterReport {
	t.Helper()
	rep, err := Register(context.Background(), c)
	if err != nil {
		t.Fatalf("%+v %v", rep, err)
	}
	return rep
}

func galleryRows(t *testing.T, p string) map[string]string {
	t.Helper()
	db, err := openSQLite(p, readOnly) // as the gallery opens it
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	res, err := db.Query("SELECT relpath, sha256 FROM files")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Close()
	out := map[string]string{}
	for res.Next() {
		var a, b string
		res.Scan(&a, &b)
		out[a] = b
	}
	return out
}

// media is every gallery file except receipts and the marker.
func (r *rig) mediaFiles() map[string]string {
	got := everything(r.media)
	for p := range got {
		if strings.HasPrefix(p, receiptDir+"/") {
			delete(got, p)
		}
	}
	return got
}

// imported asserts exactly these media files (no temporaries) and a row for each.
func (r *rig) imported(want map[string]string) {
	r.t.Helper()
	got, rows := r.mediaFiles(), galleryRows(r.t, r.galleryDB)
	if len(got) != len(want) || len(rows) != len(want) {
		r.t.Fatalf("files %v, rows %v, want %v", got, rows, want)
	}
	for p, body := range want {
		if got[p] != body || rows[p] != hashToken(body) {
			r.t.Fatalf("%s: file %q, row %s", p, got[p], rows[p])
		}
	}
}

// exec writes to a database the way another program would, and fails loudly.
func exec(t *testing.T, p, query string, args ...any) {
	t.Helper()
	db, err := openSQLite(p, "mode=rw") // the test path holds '?' and '#': it must be escaped
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

var (
	oldFiles = map[string]string{"old/x.jpg": "already there"}
	newFiles = map[string]string{"a.jpg": "first", "b.mp4": "second"}
	after    = map[string]string{"old/x.jpg": "already there", "alice-camera/2026-11/a.jpg": "first", "alice-camera/2026-11/b.mp4": "second"}
)

func TestPlaceThenRegisterOnceEach(t *testing.T) {
	r := uploaded(t, oldFiles, oldFiles, newFiles)
	state := t.TempDir()

	dry := r.placeCfg(state)
	dry.Apply = false
	before := r.gallery()
	if rep := place(t, dry); len(rep.Pending) != 2 || r.gallery() != before {
		t.Fatalf("dry run: %+v", rep)
	}
	if rep := place(t, r.placeCfg(state)); len(rep.Placed) != 2 || len(rep.Refused) != 0 {
		t.Fatalf("%+v", rep)
	}
	if len(galleryRows(t, r.galleryDB)) != 1 {
		t.Fatal("place wrote the database")
	}
	// A COPY: changing the inbox file afterwards must not touch the gallery file.
	a, _ := os.Stat(filepath.Join(r.library, "alice-camera/2026-11/a.jpg"))
	b, _ := os.Stat(filepath.Join(r.media, "alice-camera/2026-11/a.jpg"))
	if os.SameFile(a, b) {
		t.Fatal("hard link: a container could change the gallery through the inbox")
	}
	if rep := place(t, r.placeCfg(state)); len(rep.Placed) != 0 || rep.Already != 2 {
		t.Fatalf("%+v", rep)
	}

	reg := r.regCfg()
	reg.Apply = false
	if rep := register(t, reg); len(rep.Pending) != 2 || len(galleryRows(t, r.galleryDB)) != 1 {
		t.Fatalf("dry run: %+v", rep)
	}
	files := r.mediaFiles()
	// register must work with the media read-only, as it is on gallery host
	chmodTree(r.media, 0o555, 0o444)
	defer chmodTree(r.media, 0o755, 0o644)
	if rep := register(t, r.regCfg()); len(rep.Added) != 2 || len(rep.Failed) != 0 {
		t.Fatalf("%+v", rep)
	}
	if got := galleryRows(t, r.regCfg().Backup); len(got) != 1 {
		t.Fatal("backup is not the database as it was", got)
	}
	if rep := register(t, r.regCfg()); len(rep.Added) != 0 || rep.Registered != 2 {
		t.Fatalf("%+v", rep)
	}
	r.imported(after)
	if len(r.mediaFiles()) != len(files) {
		t.Fatal("register wrote to the media")
	}
}

func chmodTree(root string, dir, file os.FileMode) {
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.Chmod(p, dir)
		}
		return os.Chmod(p, file)
	})
}

func TestBackedUpOnlyOnceInTheGallery(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	h, _, _, token := setup(t)
	h.uploader, h.checker = r.u, r.u.checker
	ask := func() (int, string) {
		req := httptest.NewRequest("POST", "/v1/check", strings.NewReader(`{"files":[{"sha256":"`+of("first").SHA256+`","size":5}]}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.DeviceHandler().ServeHTTP(w, req)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	want := func(state string) {
		t.Helper()
		if code, body := ask(); code != 200 || body != `{"galleryDisk":"gallery","states":["`+state+`"]}` {
			t.Fatal(code, body, state)
		}
	}
	want("pending")
	place(t, r.placeCfg(t.TempDir()))
	want("pending") // placed, but the gallery does not list it yet
	register(t, r.regCfg())
	want("indexed")
	drain(r.u.checker)
	want("verified")
	r.want(spec("first", "a.jpg"), 0, "", upDone, 0)

	// the gallery disk goes away: no answer at all, rather than a wrong one
	os.Rename(r.mediaMarker, r.mediaMarker+".away")
	if code, body := ask(); code != 503 || !strings.Contains(body, "storage unavailable") {
		t.Fatal(code, body)
	}
	if _, code, err := r.call(spec("first", "a.jpg"), 0, ""); code != http.StatusServiceUnavailable || !errors.Is(err, errUnavailable) {
		t.Fatal(code, err)
	}
	os.Rename(r.mediaMarker+".away", r.mediaMarker)
	want("indexed") // old proofs were dropped
}

func TestPlaceCrashAtEveryStep(t *testing.T) {
	for _, step := range []string{"copied", "placed", "receipted"} {
		t.Run(step, func(t *testing.T) {
			r := uploaded(t, oldFiles, oldFiles, newFiles)
			c := r.placeCfg(t.TempDir())
			c.crash = func(at string) error {
				if at == step {
					return errors.New("killed")
				}
				return nil
			}
			if _, err := Place(context.Background(), c); err == nil {
				t.Fatal("did not crash")
			}
			c.crash = nil
			place(t, c)
			register(t, r.regCfg())
			r.imported(after)
		})
	}
}

func TestRegisterCrashAtEveryStep(t *testing.T) {
	for _, step := range []string{"inserted", "committed"} {
		t.Run(step, func(t *testing.T) {
			r := uploaded(t, oldFiles, oldFiles, newFiles)
			place(t, r.placeCfg(t.TempDir()))
			c := r.regCfg()
			c.crash = func(at string) error {
				if at == step {
					return errors.New("killed")
				}
				return nil
			}
			if _, err := Register(context.Background(), c); err == nil {
				t.Fatal("did not crash")
			}
			c.crash = nil
			register(t, c)
			r.imported(after)
		})
	}
}

// ---- hostile inbox: containers can write anything there

func (r *rig) manifest(name string, m any) {
	b, _ := json.Marshal(m)
	if err := os.WriteFile(filepath.Join(r.outbox, name), b, 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func claim(rel, body string) row { return row{rel, int64(len(body)), 0, hashToken(body)} }

func (r *rig) put(rel, body string) {
	p := filepath.Join(r.library, rel)
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// refused runs place and asserts nothing at all reached the media.
func (r *rig) refused(c PlaceConfig, n int) {
	r.t.Helper()
	before := r.mediaFiles()
	rep := place(r.t, c)
	if len(rep.Refused) != n || len(rep.Placed) != 0 || len(r.mediaFiles()) != len(before) {
		r.t.Fatalf("%+v; media %v", rep, r.mediaFiles())
	}
}

func TestPlaceRefusesLinksOutOfTheInbox(t *testing.T) {
	secret := filepath.Join(t.TempDir(), "secret.jpg")
	os.WriteFile(secret, []byte("host secret"), 0o600)
	cases := map[string]func(r *rig, m row){
		"file is a link": func(r *rig, m row) {
			os.MkdirAll(filepath.Join(r.library, "alice-camera/2026-11"), 0o755)
			os.Symlink(secret, filepath.Join(r.library, m.Rel))
		},
		"month folder is a link": func(r *rig, m row) {
			os.MkdirAll(filepath.Join(r.library, "alice-camera"), 0o755)
			os.Symlink(filepath.Dir(secret), filepath.Join(r.library, "alice-camera/2026-11"))
		},
		"library is a link": func(r *rig, m row) {
			elsewhere := t.TempDir()
			os.MkdirAll(filepath.Join(elsewhere, "alice-camera/2026-11"), 0o755)
			os.WriteFile(filepath.Join(elsewhere, m.Rel), []byte("host secret"), 0o644)
			os.RemoveAll(r.library)
			os.Symlink(elsewhere, r.library)
		},
		"fifo": func(r *rig, m row) {
			os.MkdirAll(filepath.Join(r.library, "alice-camera/2026-11"), 0o755)
			syscall.Mkfifo(filepath.Join(r.library, m.Rel), 0o644)
		},
	}
	for name, attack := range cases {
		t.Run(name, func(t *testing.T) {
			r := uploaded(t, nil, nil, nil)
			// the attacker knows the content, so size and hash would match
			m := claim("alice-camera/2026-11/secret.jpg", "host secret")
			attack(r, m)
			r.manifest(m.id(), m)
			if name == "library is a link" { // the disk guard stops this one first
				if _, err := Place(context.Background(), r.placeCfg(t.TempDir())); err == nil {
					t.Fatal("accepted")
				}
				if len(r.mediaFiles()) != 0 {
					t.Fatal("copied")
				}
				return
			}
			r.refused(r.placeCfg(t.TempDir()), 1)
		})
	}
}

func TestOpenBeneathRefusesEveryKindOfEscape(t *testing.T) {
	base, out := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(out, "f"), []byte("x"), 0o644)
	os.Mkdir(filepath.Join(base, "d"), 0o755)
	os.WriteFile(filepath.Join(base, "d/ok"), []byte("x"), 0o644)
	os.Symlink(out, filepath.Join(base, "dirlink"))
	os.Symlink(filepath.Join(out, "f"), filepath.Join(base, "d/filelink"))
	os.Symlink("ok", filepath.Join(base, "d/innerlink"))
	for _, bad := range []string{"dirlink/f", "d/filelink", "d/innerlink", "../x", "/etc/passwd", "d/../d/ok", "d", "", "."} {
		if f, err := openBeneath(base, bad, false); err == nil {
			f.Close()
			t.Error("opened", bad)
		}
	}
	if _, err := openBeneath(base, "dirlink", true); err == nil {
		t.Error("opened a linked directory")
	}
	if b, err := readBeneath(base, "d/ok", 10); err != nil || string(b) != "x" {
		t.Fatal(err)
	}
}

func TestPlaceRefusesLinkedOutboxAndManifest(t *testing.T) {
	r := uploaded(t, nil, nil, nil)
	m := claim("alice-camera/2026-11/a.jpg", "body")
	r.put(m.Rel, "body")
	real := filepath.Join(t.TempDir(), "m.json")
	b, _ := json.Marshal(m)
	os.WriteFile(real, b, 0o644)
	os.Symlink(real, filepath.Join(r.outbox, m.id()))
	r.refused(r.placeCfg(t.TempDir()), 1)
}

func TestPlaceAddsOnlyToAllowedLabels(t *testing.T) {
	r := uploaded(t, oldFiles, oldFiles, nil)
	// everything else is in order: the file exists and matches, only the folder is not ours
	for i, rel := range []string{"archive-sorted/2026-11/a.jpg", "bob-camera/2026-11/a.jpg", "old/2026-11/a.jpg"} {
		body := "wanted " + string(rune('1'+i))
		r.put(rel, body)
		m := claim(rel, body)
		r.manifest(m.id(), m)
	}
	r.refused(r.placeCfg(t.TempDir()), 3)
	c := r.placeCfg(t.TempDir())
	c.Labels = []string{"bob-camera"}
	if rep := place(t, c); len(rep.Placed) != 1 || rep.Placed[0] != "bob-camera/2026-11/a.jpg" {
		t.Fatalf("%+v", rep)
	}
}

func TestPlaceRefusesBadManifests(t *testing.T) {
	r := uploaded(t, oldFiles, oldFiles, nil)
	bad := []row{
		claim("archive-sorted/2026-11/a.jpg", "1"), // a label that is not allowed
		claim("bob-camera/2026-11/a.jpg", "2"),
		claim("alice-camera/../../etc/a.jpg", "3"),
		claim("alice-camera/2026-11/../a.jpg", "4"),
		claim("alice-camera/2026-11/a.sh", "5"),
		claim("alice-camera/2026-11/.hidden.jpg", "6"),
		claim(receiptDir+"/2026-11/a.jpg", "7"),
		claim("alice-camera/2026-11/big.jpg", strings.Repeat("x", 1001)),
	}
	for i, m := range bad {
		r.put("alice-camera/2026-11/a.jpg", string(rune('1'+i)))
		r.manifest(m.id(), m)
	}
	lie := claim("alice-camera/2026-11/lie.jpg", "claimed")
	r.put(lie.Rel, "swapped") // same size, other content
	r.manifest(lie.id(), lie)
	grew := claim("alice-camera/2026-11/grew.jpg", "short")
	r.put(grew.Rel, "short and more")
	r.manifest(grew.id(), grew)
	r.manifest("wrong-name.json", claim("alice-camera/2026-11/n.jpg", "n"))
	os.WriteFile(filepath.Join(r.outbox, "junk.json"), []byte("{{"), 0o644)
	os.WriteFile(filepath.Join(r.outbox, "huge.json"), []byte(strings.Repeat(" ", maxManifest+5)), 0o644)
	r.refused(r.placeCfg(t.TempDir()), len(bad)+5)
}

func TestPlaceNeverOverwrites(t *testing.T) {
	theirs := map[string]string{"alice-camera/2026-11/A.JPG": "someone else's"}
	r := uploaded(t, theirs, theirs, map[string]string{"a.jpg": "first"})
	place(t, r.placeCfg(t.TempDir()))
	register(t, r.regCfg())
	got := r.mediaFiles()
	if got["alice-camera/2026-11/A.JPG"] != "someone else's" || len(got) != 2 {
		t.Fatal(got)
	}
	if got["alice-camera/2026-11/a__"+of("first").SHA256[:12]+".jpg"] != "first" {
		t.Fatal(got)
	}
}

func TestPlaceDailyLimitsSurviveCrashesAndResetNextDay(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles) // 5 and 6 bytes
	state := t.TempDir()
	c := r.placeCfg(state)
	c.DailyFiles = 1
	if rep := place(t, c); len(rep.Placed) != 1 || rep.Waiting == "" {
		t.Fatalf("%+v", rep)
	}
	if rep := place(t, c); len(rep.Placed) != 0 || rep.Waiting == "" {
		t.Fatalf("%+v", rep)
	}
	c.now = func() time.Time { return time.Now().Add(24 * time.Hour) }
	if rep := place(t, c); len(rep.Placed) != 1 || rep.Waiting != "" {
		t.Fatalf("%+v", rep)
	}

	r = uploaded(t, nil, nil, newFiles)
	c = r.placeCfg(t.TempDir())
	c.DailyBytes = 8
	if rep := place(t, c); len(rep.Placed) != 1 || rep.Waiting == "" {
		t.Fatalf("%+v", rep)
	}
	c = r.placeCfg(t.TempDir())
	c.MinFree = 1 << 62
	if rep := place(t, c); rep.Waiting != "not enough free space" || len(rep.Placed) != 0 {
		t.Fatalf("%+v", rep)
	}
	// unreadable totals must not mean "no limit"
	c = r.placeCfg(t.TempDir())
	os.WriteFile(filepath.Join(c.State, "budget.json"), []byte("garbage"), 0o600)
	if rep := place(t, c); len(rep.Placed) != 0 {
		t.Fatalf("%+v", rep)
	}
}

func TestRegisterRefusesDifferentOrMissingFilesAndTakenNames(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	place(t, r.placeCfg(t.TempDir()))
	os.WriteFile(filepath.Join(r.media, "alice-camera/2026-11/a.jpg"), []byte("FIRST"), 0o644)
	exec(t, r.galleryDB, "INSERT INTO files VALUES ('alice-camera/2026-11/b.mp4',1,0,?,0)", of("z").SHA256)
	rep := register(t, r.regCfg())
	if len(rep.Failed) != 2 || len(rep.Added) != 0 {
		t.Fatalf("%+v", rep)
	}
	if galleryRows(t, r.galleryDB)["alice-camera/2026-11/b.mp4"] != of("z").SHA256 {
		t.Fatal("row replaced")
	}
}

func TestRegisterOneAtATimeAndNoBackupNoChange(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	place(t, r.placeCfg(t.TempDir()))
	unlock, err := lockFile(r.galleryDB + ".register-lock")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Register(context.Background(), r.regCfg()); err == nil {
		t.Fatal("ran beside another")
	}
	unlock()
	for _, c := range []RegisterConfig{func() RegisterConfig {
		c := r.regCfg()
		c.Backup = filepath.Join(t.TempDir(), "missing-dir/b.db")
		return c
	}(), func() RegisterConfig { c := r.regCfg(); c.KeepFree = 1 << 62; return c }()} {
		if _, err := Register(context.Background(), c); err == nil {
			t.Fatal("continued without a backup")
		}
		if len(galleryRows(t, r.galleryDB)) != 0 {
			t.Fatal("rows added")
		}
	}
}

// ---- the disk is not there

func TestGuard(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "sub"), 0o755)
	marker := filepath.Join(dir, "m")
	os.WriteFile(marker, nil, 0o644)
	g := Guard{Marker: marker}
	if err := g.Check(dir, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}
	os.Symlink(dir, filepath.Join(dir, "link"))
	for name, bad := range map[string]error{
		"no marker configured": Guard{}.Check(dir),
		"marker missing":       Guard{Marker: marker + "x"}.Check(dir),
		"marker is a dir":      Guard{Marker: dir}.Check(dir),
		"marker missing alone": Guard{Marker: marker + "x"}.Check(),
		"marker is dir alone":  Guard{Marker: dir}.Check(),
		"dir missing":          g.Check(filepath.Join(dir, "nope")),
		"dir is a link":        g.Check(filepath.Join(dir, "link")),
		"other filesystem":     g.Check("/proc"),
		"not a mount point":    Guard{Marker: marker, MountPoint: filepath.Join(dir, "sub")}.Check(),
	} {
		if !errors.Is(bad, errUnavailable) {
			t.Error(name, bad)
		}
	}
	if err := (Guard{Marker: marker, MountPoint: "/proc"}).Check(); err != nil {
		t.Fatal(err)
	}
}

func TestMissingDiskChangesNothingAndForgetsNothing(t *testing.T) {
	r := uploaded(t, oldFiles, oldFiles, newFiles)
	state := t.TempDir()
	// what an unmounted disk looks like: the path exists, empty, without the marker
	away := r.inbox + ".disk"
	os.Rename(r.inbox, away)
	os.Mkdir(r.inbox, 0o755)

	ctx := context.Background()
	r.u.Sweep(ctx, time.Now().Add(30*24*time.Hour)) // would expire and rehash everything
	if _, err := r.u.Prune(ctx); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if waiting, err := r.u.pending(ctx, of("first")); waiting || !errors.Is(err, errUnavailable) {
		t.Fatal(waiting, err)
	}
	if _, code, err := r.call(spec("third", "c.jpg"), 0, "third"); code != 503 || !errors.Is(err, errUnavailable) {
		t.Fatal(code, err)
	}
	if _, err := Place(ctx, r.placeCfg(state)); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	r.restart() // the hub still starts
	if left, _ := os.ReadDir(r.inbox); len(left) != 0 {
		t.Fatal("wrote to the stand-in directory", left)
	}
	if left, _ := os.ReadDir(state); len(left) != 0 {
		t.Fatal("place wrote state", left)
	}
	if rows, _ := r.u.rowsFor(ctx, ""); len(rows) != 2 {
		t.Fatal("forgot uploads because the disk was away", rows)
	}
	os.Remove(r.inbox) // even the directory is gone: it must not be recreated
	r.u.Sweep(ctx, time.Now())
	r.restart()
	if _, err := os.Stat(r.inbox); err == nil {
		t.Fatal("created the inbox")
	}

	os.Rename(away, r.inbox) // the disk is back: everything continues
	r.want(spec("third", "c.jpg"), 0, "third", upPending, 0)
	if rep := place(t, r.placeCfg(state)); len(rep.Placed) != 3 {
		t.Fatalf("%+v", rep)
	}
}

func TestMissingMediaDisk(t *testing.T) {
	r := uploaded(t, oldFiles, oldFiles, newFiles)
	place(t, r.placeCfg(t.TempDir()))
	os.Rename(r.mediaMarker, r.mediaMarker+".away")
	before, _ := os.ReadFile(r.galleryDB)
	if _, err := Register(context.Background(), r.regCfg()); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if _, err := Place(context.Background(), r.placeCfg(t.TempDir())); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if now, _ := os.ReadFile(r.galleryDB); string(now) != string(before) {
		t.Fatal("database touched")
	}
	// gone between reading the files and committing the rows
	os.Rename(r.mediaMarker+".away", r.mediaMarker)
	c := r.regCfg()
	c.crash = func(step string) error {
		if step == "inserted" {
			return os.Rename(r.mediaMarker, r.mediaMarker+".away")
		}
		return nil
	}
	if _, err := Register(context.Background(), c); !errors.Is(err, errUnavailable) {
		t.Fatal(err)
	}
	if len(galleryRows(t, r.galleryDB)) != 1 {
		t.Fatal("rows committed for a disk that had gone")
	}
}

// ---- inbox upkeep

func TestReconcileDropsDamagedUploadsAndRestoresManifests(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	os.WriteFile(filepath.Join(r.library, "alice-camera/2026-11/a.jpg"), []byte("FIRST"), 0o644) // another container
	for p := range everything(r.outbox) {
		os.Remove(filepath.Join(r.outbox, p))
	}
	r.restart()
	r.u.Sweep(context.Background(), time.Now())
	r.stored(map[string]string{"alice-camera/2026-11/b.mp4": "second"})
	r.want(spec("first", "a.jpg"), 0, "", upSend, 0) // the phone sends it again
}

func TestPruneOnlyAfterTheGalleryCopyIsRehashed(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	prune := func(want int) {
		t.Helper()
		if n, err := r.u.Prune(context.Background()); err != nil || n != want {
			t.Fatal(n, err)
		}
	}
	prune(0)
	place(t, r.placeCfg(t.TempDir()))
	prune(0) // placed is not enough: the gallery must list it
	register(t, r.regCfg())
	os.WriteFile(filepath.Join(r.media, "alice-camera/2026-11/a.jpg"), []byte("FIRST"), 0o644)
	prune(1)
	if got := everything(r.library); len(got) != 1 || got["alice-camera/2026-11/a.jpg"] != "first" {
		t.Fatal("the only good copy must stay", got)
	}
	if len(everything(r.outbox)) != 1 {
		t.Fatal("manifest not removed")
	}
	if s, _ := r.u.checker.State(context.Background(), of("second")); s != stateVerified {
		t.Fatal(s)
	}
}

func TestPruneRefusesWhenBothPathsAreOneFile(t *testing.T) {
	r := uploaded(t, nil, nil, newFiles)
	os.MkdirAll(filepath.Join(r.media, "alice-camera"), 0o755)
	os.Symlink(filepath.Join(r.library, "alice-camera/2026-11"), filepath.Join(r.media, "alice-camera/2026-11"))
	exec(t, r.galleryDB, "INSERT INTO files VALUES ('alice-camera/2026-11/a.jpg',5,0,?,0)", of("first").SHA256)
	if len(galleryRows(t, r.galleryDB)) != 1 {
		t.Fatal("setup: the row is not there")
	}
	if n, err := r.u.Prune(context.Background()); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	if len(everything(r.library)) != 2 {
		t.Fatal("deleted the only copy")
	}
}

func TestRefreshSnapshotOnlyWhenChanged(t *testing.T) {
	live := uploaded(t, oldFiles, oldFiles, nil)
	snap := filepath.Join(t.TempDir(), "snapshot.db")
	refresh := func(want bool) {
		t.Helper()
		if wrote, err := RefreshSnapshot(live.galleryDB, snap, 0); err != nil || wrote != want {
			t.Fatal(wrote, err)
		}
	}
	refresh(true)
	refresh(false)
	c, err := OpenChecker(snap, live.media, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	exec(t, live.galleryDB, "INSERT INTO files VALUES ('n.jpg',1,0,?,0)", of("n").SHA256)
	state(t, c, "n", stateUnknown) // the hub reads the copy
	refresh(true)
	refresh(false)
	state(t, c, "n", stateIndexed) // and picks up the new one
	os.Chtimes(live.galleryDB, time.Now(), time.Now().Add(time.Hour))
	if _, err := RefreshSnapshot(live.galleryDB, snap, 1<<62); err == nil {
		t.Fatal("ignored the free space limit")
	}
}
