package gallery

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// trashFixture: files, camera models by content, and Trash in its own database.
func trashFixture(t *testing.T, files map[string]string, models map[string]string) (*GalleryHandler, *Auth, string) {
	t.Helper()
	g, auth := appFixture(t, files, 0)
	g.db.Close()
	dir := filepath.Dir(g.mediaRoot)
	dbPath := filepath.Join(dir, "inv.db")
	c, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{"CREATE TABLE media_info (sha256 TEXT PRIMARY KEY, make TEXT, model TEXT, status TEXT, scanned_at INTEGER)",
		"CREATE TABLE devices (model TEXT PRIMARY KEY, label TEXT, type TEXT)"} {
		if _, err := c.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	for body, model := range models {
		c.Exec("INSERT INTO media_info VALUES (?,'',?,'ok',0)", appSHA(body), model)
	}
	c.Close()
	if g.db, err = OpenDB(dbPath); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.db.Close() })
	if err := configureGroups("BOB=bob-*,phone-bob-old;OTHER=other-*;ALICE=*"); err != nil {
		t.Fatal(err)
	}
	edits := filepath.Join(dir, "edits.db")
	if g.edits, err = OpenEditsDB(edits); err != nil {
		t.Fatal(err)
	}
	opened := g.edits
	t.Cleanup(func() { opened.Close(); trashedPaths.Store(nil) })
	auth.modelOwners = map[string]string{"MODEL-B": "bob", "Phone A": "alice", "CAMERA-C": "alice"}
	return g, auth, dbPath
}

func appPost(h http.Handler, account, target, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", target, bytes.NewBufferString(body))
	r.Header.Set("X-Account", account)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func keys(pairs ...string) string {
	var out []TrashKey
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, TrashKey{appSHA(pairs[i]), pairs[i+1]})
	}
	b, _ := json.Marshal(map[string]any{"items": out})
	return string(b)
}

func sortedNames(t *testing.T, h http.Handler, account, scope string) string {
	names, _ := appListOf(t, h, account, "scope="+scope+"&kind=all&sort=newest")
	sort.Strings(names)
	return strings.Join(names, " ")
}

var ownedFiles = map[string]string{
	"bob-camera/2026-05/folder.jpg":              "in bob folder",
	"bob-misc/2026-05/gcam-in-bob.jpg":           "alice camera in a bob folder",
	"phone-bob-old/2023-04/early.jpg":       "april",
	"archive-sorted/2022-01/phone-b-old.jpg": "phone B in the archive",
	"archive-sorted/2022-01/nocam-c.jpg":     "camera C in the archive",
	"archive-sorted/2022-01/nomodel.jpg":   "no camera recorded",
	"other-bob/2022-01/phone-b-of-bob.jpg":        "phone B in an other folder",
}
var ownedModels = map[string]string{"phone B in the archive": "MODEL-B", "phone B in an other folder": "MODEL-B",
	"alice camera in a bob folder": "Phone A", "camera C in the archive": "CAMERA-C", "in bob folder": "MODEL-B"}

func TestMine(t *testing.T) {
	g, auth, _ := trashFixture(t, ownedFiles, ownedModels)
	h := g.AppHandler(auth)
	for account, want := range map[string]string{
		"bob": "early.jpg folder.jpg gcam-in-bob.jpg phone-b-old.jpg", // bob's folders, and bob's camera's in the archive
		"alice": "nocam-c.jpg nomodel.jpg",
	} {
		if got := sortedNames(t, h, account, "mine"); got != want {
			t.Errorf("%s mine: %q, want %q", account, got, want)
		}
	}
	if w := appGet(h, "kid", "/app/list?scope=mine&kind=all&sort=newest"); w.Code != 404 {
		t.Error("an account with nothing of its own:", w.Code)
	}
	// every entry is under exactly one name, and the lists agree with it
	_, p := appListOf(t, h, "bob", "scope=family&kind=all&sort=newest")
	got := map[string]string{}
	for _, i := range p.Items {
		got[i.Name] = i.Owner + "/" + i.Place
	}
	want := map[string]string{"folder.jpg": "BOB/BOB", "gcam-in-bob.jpg": "BOB/BOB", "early.jpg": "BOB/BOB", "phone-b-old.jpg": "BOB/ALICE",
		"nocam-c.jpg": "ALICE/ALICE", "nomodel.jpg": "ALICE/ALICE", "phone-b-of-bob.jpg": "OTHER/OTHER"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("owners:\n got %v\nwant %v", got, want)
	}
	// paging through "mine" gives the same set
	var paged []string
	cursor := ""
	for range 10 {
		names, p := appListOf(t, h, "bob", "scope=mine&kind=all&sort=largest&limit=1&cursor="+cursor)
		paged = append(paged, names...)
		if cursor = p.Next; cursor == "" {
			break
		}
	}
	sort.Strings(paged)
	if strings.Join(paged, " ") != sortedNames(t, h, "bob", "mine") {
		t.Fatal("paged:", paged)
	}
}

func TestTrash(t *testing.T) {
	files := map[string]string{
		"archive-sorted/2022-01/junk.jpg":       "junk",
		"archive-low-res-sorted/2022-01/jk.jpg": "junk", // a duplicate in the same group
		"bob-camera/2022-01/shared.jpg":               "shared",
		"alice-camera/2022-01/shared2.jpg":              "shared", // the same picture, another person's folder
		"bob-camera/2022-01/video.mp4":                "a longer video",
		"backups/2022-01/secret.db":                  "secret",
	}
	g, auth, dbPath := trashFixture(t, files, nil)
	h := g.AppHandler(auth)
	before, _ := os.ReadFile(dbPath)
	snapshot := func() string {
		var out []string
		filepath.Walk(g.mediaRoot, func(p string, i os.FileInfo, err error) error {
			if err == nil && !i.IsDir() {
				b, _ := os.ReadFile(p)
				out = append(out, fmt.Sprint(p, i.Mode(), i.ModTime().UnixNano(), string(b)))
			}
			return nil
		})
		return strings.Join(out, "\n")
	}
	media := snapshot()
	trashList := func() appTrash {
		var out appTrash
		w := appGet(h, "alice", "/app/trash")
		if w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}
	web := func() int {
		r, err := g.db.Browse("", "", "", 100, false, false, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.Total
	}
	if web() != 6 {
		t.Fatal(web())
	}
	// any account may trash anyone's: bob trashes from the ALICE archive; both copies in that group go
	if w := appPost(h, "bob", "/app/trash", keys("junk", "ALICE")); w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":1`) {
		t.Fatal(w.Code, w.Body)
	}
	if got := sortedNames(t, h, "alice", "family"); got != "shared.jpg shared2.jpg video.mp4" || web() != 4 {
		t.Fatal("after trash:", got, web())
	}
	found, err := g.db.Search("j", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		if appSHA("junk") == f.SHA256 {
			t.Fatal("search still shows it:", f.RelPath)
		}
	}
	if l := trashList(); l.Total != 1 || l.Bytes != 4 || l.Kept != 0 || l.Items[0].By != "bob" || l.Items[0].Month != "2022-01" {
		t.Fatalf("%+v", l)
	}
	// still viewable from Trash
	if w := appGet(h, "alice", "/app/file/"+appSHA("junk")); w.Code != 200 || w.Body.String() != "junk" {
		t.Fatal("view from Trash:", w.Code)
	}
	// again: nothing changes
	if w := appPost(h, "alice", "/app/trash", keys("junk", "ALICE")); !strings.Contains(w.Body.String(), `"changed":0`) {
		t.Fatal(w.Body)
	}
	// a picture in two people's folders: one goes, the other stays, no room is counted for it
	appPost(h, "alice", "/app/trash", keys("shared", "BOB"))
	if got := sortedNames(t, h, "alice", "family"); got != "shared2.jpg video.mp4" {
		t.Fatal(got)
	}
	if l := trashList(); l.Total != 2 || l.Bytes != 4 || l.Kept != 1 {
		t.Fatalf("shared kept: %+v", l)
	}
	appPost(h, "alice", "/app/trash", keys("shared", "ALICE"))
	if l := trashList(); l.Total != 3 || l.Bytes != 4+6 || l.Kept != 0 {
		t.Fatalf("shared gone, counted once: %+v", l)
	}
	// all or none: one wrong item and nothing moves; other kinds of file cannot be trashed
	for _, bad := range []string{keys("a longer video", "BOB", "nothing here", "BOB"), keys("a longer video", "ALICE"), keys("secret", "ALICE")} {
		if w := appPost(h, "alice", "/app/trash", bad); w.Code != 400 {
			t.Fatal(bad, w.Code)
		}
	}
	if trashList().Total != 3 {
		t.Fatal("a refused request moved something")
	}
	for _, bad := range []string{``, `{}`, `{"items":[]}`, `{"items":[{"sha":"x","place":"ALICE"}]}`,
		`{"items":[` + strings.TrimSuffix(strings.Repeat(`{"sha":"`+appSHA("junk")+`","place":"ALICE"},`, 201), ",") + `]}`} {
		if w := appPost(h, "alice", "/app/trash", bad); w.Code != 400 {
			t.Fatal("bad body accepted:", w.Code)
		}
	}
	if w := appPost(h, "zz", "/app/restore", keys("junk", "ALICE")); w.Code != 403 {
		t.Fatal("unknown account:", w.Code)
	}
	// a restarted gallery hides the same things before serving; a copy added later is hidden too
	trashedPaths.Store(nil)
	if err := g.RefreshTrash(); err != nil || web() != 2 {
		t.Fatal("after restart:", err, web())
	}
	c, _ := sql.Open("sqlite", dbPath)
	c.Exec("INSERT INTO files VALUES ('archive-sorted/2023-02/junk-again.jpg',4,0,?,0)", appSHA("junk"))
	c.Close()
	g.RefreshTrash()
	if web() != 2 {
		t.Fatal("a later copy shows:", web())
	}
	c, _ = sql.Open("sqlite", dbPath)
	c.Exec("DELETE FROM files WHERE relpath LIKE '%junk-again.jpg'")
	c.Close()
	// restore, by anyone
	if w := appPost(h, "kid", "/app/restore", keys("junk", "ALICE", "shared", "BOB", "shared", "ALICE")); w.Code != 200 || !strings.Contains(w.Body.String(), `"changed":3`) {
		t.Fatal(w.Code, w.Body)
	}
	if web() != 6 || trashList().Total != 0 || trashList().Bytes != 0 {
		t.Fatal("after restore:", web())
	}
	var log string
	rows, _ := g.edits.conn.Query("SELECT action || ' ' || by_account FROM trash_log ORDER BY id")
	for rows.Next() {
		var s string
		rows.Scan(&s)
		log += s + ";"
	}
	rows.Close()
	if log != "trash bob;trash alice;trash alice;restore kid;restore kid;restore kid;" {
		t.Fatal("log:", log)
	}
	// nothing but Trash was changed: no media file, no inventory row
	if snapshot() != media {
		t.Fatal("a media file changed")
	}
	c, _ = sql.Open("sqlite", dbPath)
	var rowsNow int
	c.QueryRow("SELECT COUNT(*) FROM files").Scan(&rowsNow)
	c.Close()
	if rowsNow != len(files) || len(before) == 0 {
		t.Fatal("inventory rows:", rowsNow)
	}
	// without an edits database there is no Trash, and listing says so
	g.edits.Close()
	g.edits = nil
	g.RefreshTrash()
	if w := appPost(h, "alice", "/app/trash", keys("junk", "ALICE")); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if _, p := appListOf(t, h, "alice", "scope=family&kind=all&sort=newest"); p.Trash != -1 {
		t.Fatal(p.Trash)
	}
}
