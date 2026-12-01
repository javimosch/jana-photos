package gallery

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func appSHA(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

// appFixture writes the files and an inventory of them; extra adds rows without files.
func appFixture(t testing.TB, files map[string]string, extra int) (*GalleryHandler, *Auth) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	dbPath := filepath.Join(dir, "inv.db")
	c, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ sql.Result, err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	must(c.Exec("CREATE TABLE files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL, sha256 TEXT, scanned_at INTEGER)"))
	for rel, body := range files {
		p := filepath.Join(root, rel)
		os.MkdirAll(filepath.Dir(p), 0755)
		os.WriteFile(p, []byte(body), 0644)
		must(c.Exec("INSERT INTO files VALUES (?,?,?,?,0)", rel, len(body), time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC).Unix(), appSHA(body)))
	}
	if extra > 0 {
		tx, _ := c.Begin()
		for i := 0; i < extra; i++ {
			rel := fmt.Sprintf("archive-sorted/%d-%02d/IMG_%07d.jpg", 2005+i%20, 1+i%12, i)
			tx.Exec("INSERT INTO files VALUES (?,?,?,?,0)", rel, 1000+(i*7919)%9000000, 1100000000+i*3000, appSHA(rel))
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	c.Close()
	db, err := OpenDB(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	old := groupRules
	if err := configureGroups("BOB=bob-*;OTHER=other-*;ALICE=*"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { groupRules = old })
	auth := &Auth{users: map[string]string{"alice": "x", "bob": "x", "kid": "x"}}
	return NewGalleryHandler(db, NewThumbCache(filepath.Join(dir, "thumbs")), root, nil), auth
}

func appGet(h http.Handler, account, target string, header ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", target, nil)
	if account != "" {
		r.Header.Set("X-Account", account)
	}
	if len(header) == 2 {
		r.Header.Set(header[0], header[1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func appListOf(t testing.TB, h http.Handler, account, query string) (names []string, p appPage) {
	t.Helper()
	w := appGet(h, account, "/app/list?"+query)
	if w.Code != 200 {
		t.Fatalf("%s %s: %d %s", account, query, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	for _, i := range p.Items {
		names = append(names, i.Name)
	}
	return
}

func TestAppAPI(t *testing.T) {
	g, auth := appFixture(t, map[string]string{
		"bob-camera/2026-05/m1.jpg":  "m1-xxxxxxxxx",
		"bob-camera/2026-04/m2.mp4":  "m2-xxxxxxxxxxxxxxxxxxxxxxxxx",
		"alice-camera/2026-05/j1.jpg":  "j1-x",
		"other-bob/2026-03/o1.png":  "o1-xxxx",
		"backups/2026-05/dump.db":   "secret database",
		"backups/2026-05/notes.txt": "secret notes",
	}, 0)
	h := g.AppHandler(auth)

	names, p := appListOf(t, h, "bob", "scope=mine&kind=all&sort=newest")
	if strings.Join(names, " ") != "m1.jpg m2.mp4" || p.Total != 2 || p.Mine != "BOB" || !p.Items[1].Video || p.Items[0].Owner != "BOB" {
		t.Fatalf("mine: %v %+v", names, p)
	}
	// everything, for everyone, photos and videos only
	if names, _ = appListOf(t, h, "bob", "scope=family&kind=all&sort=largest"); strings.Join(names, " ") != "m2.mp4 m1.jpg o1.png j1.jpg" {
		t.Fatalf("family largest: %v", names)
	}
	if names, _ = appListOf(t, h, "alice", "scope=family&kind=videos&sort=newest"); strings.Join(names, " ") != "m2.mp4" {
		t.Fatalf("videos: %v", names)
	}
	// page by page gives the same order, each item once
	for _, sort := range []string{"newest", "largest"} {
		whole, _ := appListOf(t, h, "alice", "scope=family&kind=all&sort="+sort)
		var paged []string
		cursor := ""
		for n := 0; n < 10; n++ {
			one, p := appListOf(t, h, "alice", "scope=family&kind=all&limit=1&sort="+sort+"&cursor="+url.QueryEscape(cursor))
			paged = append(paged, one...)
			if cursor = p.Next; cursor == "" {
				break
			}
		}
		if strings.Join(paged, " ") != strings.Join(whole, " ") {
			t.Fatalf("%s paged %v, whole %v", sort, paged, whole)
		}
	}
	// accounts: unknown, none and malformed are refused on every route
	good := appSHA("m1-xxxxxxxxx")
	for _, account := range []string{"", "zz", "../alice", "ALICE"} {
		for _, target := range []string{"/app/list?scope=family&kind=all&sort=newest", "/app/file/" + good, "/app/thumb/" + good} {
			if w := appGet(h, account, target); w.Code != 403 {
				t.Fatalf("%q %s: %d", account, target, w.Code)
			}
		}
	}
	if w := appGet(h, "kid", "/app/list?scope=family&kind=all&sort=newest"); w.Code != 200 {
		t.Fatal("family viewing is shared:", w.Code)
	}
	// other kinds of file are never served, whoever asks
	for _, secret := range []string{"secret database", "secret notes"} {
		for _, route := range []string{"/app/file/", "/app/thumb/"} {
			if w := appGet(h, "alice", route+appSHA(secret)); w.Code != 404 || strings.Contains(w.Body.String(), "secret") {
				t.Fatalf("%s%s: %d %s", route, secret, w.Code, w.Body)
			}
		}
	}
	if w := appGet(h, "bob", "/app/file/"+good); w.Code != 200 || w.Body.String() != "m1-xxxxxxxxx" {
		t.Fatal("file:", w.Code, w.Body)
	}
	if w := appGet(h, "bob", "/app/file/"+good, "Range", "bytes=3-5"); w.Code != 206 || w.Body.String() != "xxx" {
		t.Fatal("range:", w.Code, w.Body)
	}
	// nothing else is reachable, and nothing but reading
	for _, target := range []string{"/api/browse", "/api/download/" + good, "/accounts", "/app/file/abc", "/app/list?scope=all&kind=all&sort=newest"} {
		if w := appGet(h, "alice", target); w.Code < 400 {
			t.Fatalf("%s: %d", target, w.Code)
		}
	}
	for _, method := range []string{"POST", "PUT", "DELETE"} {
		r := httptest.NewRequest(method, "/app/file/"+good, nil)
		r.Header.Set("X-Account", "alice")
		w := httptest.NewRecorder()
		if h.ServeHTTP(w, r); w.Code < 400 {
			t.Fatalf("%s: %d", method, w.Code)
		}
	}
}

// A library about the size of the live one. Run with -v to see the times.
func TestAppListLargeLibrary(t *testing.T) {
	if testing.Short() {
		t.Skip("slow")
	}
	g, auth := appFixture(t, map[string]string{"bob-camera/2026-05/m1.jpg": "m1"}, 155000)
	h := g.AppHandler(auth)
	for _, q := range []string{"scope=family&kind=all&sort=newest", "scope=mine&kind=all&sort=newest", "scope=family&kind=videos&sort=newest", "scope=family&kind=all&sort=largest"} {
		start := time.Now()
		_, p := appListOf(t, h, "alice", q+"&limit=60")
		first := time.Since(start)
		var second time.Duration
		if p.Next != "" {
			start = time.Now()
			appListOf(t, h, "alice", q+"&limit=60&cursor="+p.Next)
			second = time.Since(start)
		}
		t.Logf("%-40s total %6d  first page %v, next %v", q, p.Total, first.Round(time.Millisecond), second.Round(time.Millisecond))
	}
}
