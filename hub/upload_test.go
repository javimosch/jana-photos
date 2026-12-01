package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

type rig struct {
	t                                                         *testing.T
	media, galleryDB                                          string // the gallery: the hub must never change it
	inbox, staging, library, outbox, own, marker, mediaMarker string
	u                                                         *Uploader
	before                                                    string
}

// everything lists all files and contents below dir.
func everything(dir string) map[string]string {
	got := map[string]string{}
	filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() != ".gallery-media-id" {
			b, _ := os.ReadFile(p)
			rel, _ := filepath.Rel(dir, p)
			got[rel] = string(b)
		}
		return nil
	})
	return got
}

func (r *rig) gallery() string {
	b, _ := os.ReadFile(r.galleryDB)
	m, _ := json.Marshal(everything(r.media))
	return hashToken(string(b)) + string(m)
}

func newRig(t *testing.T, files, rows map[string]string) *rig {
	c := library(t, files, rows)
	var seq int
	var name, db string
	if err := c.sources[0].inv.db.QueryRow("PRAGMA database_list").Scan(&seq, &name, &db); err != nil {
		t.Fatal(err)
	}
	base := t.TempDir()
	inbox := filepath.Join(base, "inbox")
	if err := os.Mkdir(inbox, 0o755); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, media: c.sources[0].root, galleryDB: db, inbox: inbox, staging: filepath.Join(inbox, "staging"),
		library: filepath.Join(inbox, "library"), outbox: filepath.Join(inbox, "outbox"), own: filepath.Join(base, "uploads.db"),
		marker: filepath.Join(inbox, ".inbox-id"), mediaMarker: filepath.Join(c.sources[0].root, ".gallery-media-id")}
	for _, m := range []string{r.marker, r.mediaMarker} {
		if err := os.WriteFile(m, []byte("id"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.restart()
	r.before = r.gallery()
	t.Cleanup(func() {
		if !t.Failed() && r.before != "" && r.gallery() != r.before {
			t.Error("the hub changed the gallery")
		}
	})
	return r
}

// restart drops everything held in memory, like a killed and restarted hub.
func (r *rig) restart() {
	if r.u != nil {
		r.u.db.Close()
	}
	c, err := OpenChecker(r.galleryDB, r.media, 0)
	if err != nil {
		r.t.Fatal(err)
	}
	c.guard = &Guard{Marker: r.mediaMarker}
	if r.u, err = OpenUploader(c, r.own, r.inbox, Guard{Marker: r.marker}, 0); err != nil {
		r.t.Fatal(err)
	}
}

func spec(body, name string) uploadSpec {
	return uploadSpec{content: of(body), NS: "alice-camera", Month: "2026-11", Name: name, Mtime: 1700000000}
}

func (r *rig) call(s uploadSpec, offset int, chunk string) (uploadReply, int, error) {
	var b []byte
	if chunk != "" {
		b = []byte(chunk)
	}
	return r.u.handle(context.Background(), "alice-phone", s, int64(offset), b)
}

func (r *rig) want(s uploadSpec, offset int, chunk, state string, at int) {
	r.t.Helper()
	got, code, err := r.call(s, offset, chunk)
	if err != nil || got.State != state || (state == upSend && got.Offset != int64(at)) {
		r.t.Fatalf("got %+v %d %v, want %s %d", got, code, err, state, at)
	}
}

// stored asserts the hub's whole end state: exactly these library files, one row
// each, nothing left in staging.
func (r *rig) stored(want map[string]string) {
	r.t.Helper()
	got := everything(r.library)
	rows := map[string]string{}
	q, err := r.u.db.Query("SELECT relpath, sha256 FROM files")
	if err != nil {
		r.t.Fatal(err)
	}
	defer q.Close()
	for q.Next() {
		var p, s string
		q.Scan(&p, &s)
		rows[p] = s
	}
	left, _ := os.ReadDir(r.staging)
	listed := everything(r.outbox)
	if len(listed) != len(want) {
		r.t.Fatalf("manifests %v for %d files", listed, len(want))
	}
	a, _ := json.Marshal(got)
	b, _ := json.Marshal(want)
	if string(a) != string(b) || len(rows) != len(want) || len(left) != 0 {
		r.t.Fatalf("files %s want %s; %d rows; %d staging leftovers", a, b, len(rows), len(left))
	}
	for p, body := range want {
		if rows[p] != hashToken(body) {
			r.t.Fatalf("row for %s is wrong", p)
		}
	}
}

func TestResumeAcrossRestartsAndRepeatedChunks(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("hello world", "a.jpg")
	r.want(s, 0, "", upSend, 0)
	r.want(s, 0, "hello", upSend, 5)
	r.restart()
	r.want(s, 0, "", upSend, 5)
	// the reply was lost and the phone sends the chunk again
	if got, code, _ := r.call(s, 0, "hello"); code != 409 || got.Offset != 5 {
		t.Fatal(got, code)
	}
	if got, code, _ := r.call(s, 9, "xx"); code != 409 || got.Offset != 5 { // a gap
		t.Fatal(got, code)
	}
	r.want(s, 5, " world", upPending, 0)
	r.want(s, 5, " world", upPending, 0) // the last reply was lost too
	r.want(s, 0, "", upPending, 0)
	r.restart()
	r.want(s, 0, "", upPending, 0)
	r.stored(map[string]string{"alice-camera/2026-11/a.jpg": "hello world"})
}

func TestUnconfirmedBytesAreDiscarded(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("hello world", "a.jpg")
	r.want(s, 0, "hello", upSend, 5)
	_, sl := r.u.slot("alice-phone", s.content)
	f, _ := os.OpenFile(sl.part, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("\x00\x00garbage") // written, never confirmed
	f.Close()
	r.restart()
	r.want(s, 0, "", upSend, 5)
	r.want(s, 5, " world", upPending, 0)
	r.stored(map[string]string{"alice-camera/2026-11/a.jpg": "hello world"})
}

func TestShortPartialFileResumesFromWhatExists(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("hello world", "a.jpg")
	r.want(s, 0, "hello", upSend, 5)
	_, sl := r.u.slot("alice-phone", s.content)
	os.Truncate(sl.part, 2)
	r.want(s, 0, "", upSend, 2)
	r.want(s, 2, "llo world", upPending, 0)
}

func TestCrashAtEveryPublishStep(t *testing.T) {
	for _, step := range []string{"recorded", "linked", "indexed"} {
		for _, by := range []string{"phone", "sweep"} {
			t.Run(step+"/"+by, func(t *testing.T) {
				r := newRig(t, nil, nil)
				s := spec("content", "a.jpg")
				r.u.crash = func(at string) error {
					if at == step {
						return errors.New("killed")
					}
					return nil
				}
				if _, _, err := r.call(s, 0, "content"); err == nil {
					t.Fatal("did not crash")
				}
				r.restart()
				if by == "phone" {
					r.want(s, 0, "", upPending, 0)
				} else {
					r.u.Sweep(context.Background(), time.Now())
				}
				r.stored(map[string]string{"alice-camera/2026-11/a.jpg": "content"})
			})
		}
	}
}

func TestWrongContentIsNeverPublishedThenQuarantined(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("right", "a.jpg")
	r.want(s, 0, "wrong", upRestart, 0)
	r.want(s, 0, "", upSend, 0)
	r.want(s, 0, "wrong", upRestart, 0)
	r.want(s, 0, "wrong", upQuarantined, 0)
	r.restart()
	r.want(s, 0, "right", upQuarantined, 0)
	if _, err := os.Stat(filepath.Join(r.library, "alice-camera")); err == nil {
		t.Fatal("something was published")
	}
	r.u.Sweep(context.Background(), time.Now().Add(partTTL+time.Hour))
	r.want(s, 0, "right", upPending, 0)
	r.stored(map[string]string{"alice-camera/2026-11/a.jpg": "right"})
}

func TestNeverOverwrites(t *testing.T) {
	// A.JPG differs only in case, which NTFS treats as the same file.
	r := newRig(t, nil, nil)
	r.want(spec("old", "A.JPG"), 0, "old", upPending, 0)
	s := spec("new", "a.jpg")
	r.want(s, 0, "new", upPending, 0)
	r.stored(map[string]string{"alice-camera/2026-11/A.JPG": "old",
		"alice-camera/2026-11/a__" + s.SHA256[:12] + ".jpg": "new"})
}

func TestForeignFileAppearingAtDestinationSurvives(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("mine", "a.jpg")
	r.u.crash = func(at string) error {
		if at == "recorded" {
			return errors.New("killed")
		}
		return nil
	}
	r.call(s, 0, "mine")
	other := filepath.Join(r.library, "alice-camera/2026-11/a.jpg")
	os.WriteFile(other, []byte("theirs"), 0o600)
	r.restart()
	r.want(s, 0, "", upPending, 0)
	if b, _ := os.ReadFile(other); string(b) != "theirs" {
		t.Fatalf("overwritten: %s", b)
	}
}

func TestKnownContentIsNotStoredTwice(t *testing.T) {
	r := newRig(t, map[string]string{"old/x.jpg": "dup"}, map[string]string{"old/x.jpg": "dup"})
	s := spec("dup", "a.jpg")
	r.want(s, 0, "", upWait, 0)
	drain(r.u.checker)
	r.want(s, 0, "", upDone, 0)
	r.stored(map[string]string{})
}

func TestDamagedStoredCopyIsReplacedByANewFile(t *testing.T) {
	r := newRig(t, map[string]string{"old/x.jpg": "rot"}, map[string]string{"old/x.jpg": "yes"})
	s := spec("yes", "a.jpg")
	r.want(s, 0, "", upWait, 0)
	drain(r.u.checker)
	r.want(s, 0, "yes", upPending, 0)
	if b, _ := os.ReadFile(filepath.Join(r.media, "old/x.jpg")); string(b) != "rot" {
		t.Fatal("touched the damaged file")
	}
}

func TestSameContentFromTwoDevices(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("shared", "a.jpg")
	m := spec("shared", "b.jpg")
	m.NS = "bob-camera"
	r.want(s, 0, "sha", upSend, 3)
	if _, _, err := r.u.handle(context.Background(), "bob-phone", m, 0, []byte("sha")); err != nil {
		t.Fatal(err)
	}
	r.want(s, 3, "red", upPending, 0)
	got, _, err := r.u.handle(context.Background(), "bob-phone", m, 3, []byte("red"))
	if err != nil || got.State != upPending {
		t.Fatal(got, err)
	}
	r.stored(map[string]string{"alice-camera/2026-11/a.jpg": "shared"})
}

func TestDiskFullKeepsThePartialFile(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("hello world", "a.jpg")
	r.want(s, 0, "hello", upSend, 5)
	r.u.minFree = 1 << 62
	if _, code, err := r.call(s, 5, " world"); code != 507 || !errors.Is(err, errNoSpace) {
		t.Fatal(code, err)
	}
	r.u.minFree = 0
	r.want(s, 0, "", upSend, 5)
	r.want(s, 5, " world", upPending, 0)
}

func TestAbandonedPartialFilesExpire(t *testing.T) {
	r := newRig(t, nil, nil)
	r.want(spec("hello world", "a.jpg"), 0, "hello", upSend, 5)
	r.u.Sweep(context.Background(), time.Now().Add(partTTL-time.Hour))
	if left, _ := os.ReadDir(r.staging); len(left) != 2 {
		t.Fatal(len(left))
	}
	r.u.Sweep(context.Background(), time.Now().Add(partTTL+time.Hour))
	r.stored(map[string]string{})
}

func TestSafeNames(t *testing.T) {
	for in, want := range map[string]string{"a.jpg": "a.jpg", "../../x.jpg": "_.._x.jpg", "a:b?.MP4": "a_b_.MP4",
		".hidden.png": "hidden.png", strings.Repeat("é", 200) + ".jpg": strings.Repeat("é", 88) + ".jpg"} {
		if got, err := safeName(in); err != nil || got != want {
			t.Errorf("%q -> %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", ".jpg", "x.sh", "x.jpg/..", "noext"} {
		if got, err := safeName(bad); err == nil {
			t.Errorf("accepted %q as %q", bad, got)
		}
	}
}

func TestUploadEndpointGuards(t *testing.T) {
	h, _, _, token := setup(t)
	call := func(auth string, change func(url.Values)) int {
		q := url.Values{"sha256": {of("x").SHA256}, "size": {"1"}, "mtime": {strconv.Itoa(1)},
			"ns": {"alice-camera"}, "month": {"2026-11"}, "name": {"a.jpg"}}
		if change != nil {
			change(q)
		}
		req := httptest.NewRequest("GET", "/v1/upload?"+q.Encode(), nil)
		req.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		h.DeviceHandler().ServeHTTP(w, req)
		return w.Code
	}
	if c := call("bad", nil); c != 401 {
		t.Fatal(c)
	}
	if c := call(token, nil); c != http.StatusForbidden { // off unless -staging is given
		t.Fatal(c)
	}
	h.uploader = newRig(t, nil, nil).u
	if c := call(token, nil); c != 200 {
		t.Fatal(c)
	}
	for k, v := range map[string]string{"ns": "bob-camera", "month": "../..", "sha256": "../x", "size": "-1", "name": "x.exe"} {
		if c := call(token, func(q url.Values) { q.Set(k, v) }); c != 400 {
			t.Error(k, v, c)
		}
	}
	h.uploading.Store("alice-phone", true)
	if c := call(token, nil); c != 429 {
		t.Fatal(c)
	}
}
