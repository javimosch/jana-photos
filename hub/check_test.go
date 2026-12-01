package hub

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func library(t *testing.T, files map[string]string, rows map[string]string) *Checker {
	root, dbPath := t.TempDir(), filepath.Join(t.TempDir(), "inv ?#.db")
	for rel, body := range files {
		os.MkdirAll(filepath.Dir(filepath.Join(root, rel)), 0o700)
		os.WriteFile(filepath.Join(root, rel), []byte(body), 0o600)
	}
	plain := filepath.Join(t.TempDir(), "i.db")
	db, err := sql.Open("sqlite", plain)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("CREATE TABLE files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL, sha256 TEXT, scanned_at INTEGER)"); err != nil {
		t.Fatal(err)
	}
	for rel, body := range rows { // what the inventory claims
		if _, err := db.Exec("INSERT INTO files (relpath,size,mtime,sha256) VALUES (?,?,0,?)", rel, len(body), hashToken(body)); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	os.Rename(plain, dbPath)
	c, err := OpenChecker(dbPath, root, 0)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func of(body string) content { return content{hashToken(body), int64(len(body))} }

func state(t *testing.T, c *Checker, body, want string) {
	t.Helper()
	got, err := c.State(context.Background(), of(body))
	if err != nil || got != want {
		t.Fatalf("%q: got %s %v, want %s", body, got, err, want)
	}
}

func drain(c *Checker) {
	for c.next(context.Background()) {
	}
}

func TestOnlyRehashedFilesAreVerified(t *testing.T) {
	c := library(t,
		map[string]string{"a/ok": "good", "a/rot": "XXXX", "b/copy": "twice"},
		map[string]string{"a/ok": "good", "a/rot": "orig", "a/gone": "lost", "a/copy": "twice", "b/copy": "twice", "../x": "escape"})
	state(t, c, "never seen", stateUnknown)
	for _, b := range []string{"good", "orig", "lost", "twice", "escape"} {
		state(t, c, b, stateIndexed)
	}
	drain(c)
	state(t, c, "good", stateVerified)
	state(t, c, "twice", stateVerified) // one good copy is enough
	for _, b := range []string{"orig", "lost", "escape"} {
		state(t, c, b, stateBroken)
	}
}

func TestProofDiesWithTheFile(t *testing.T) {
	c := library(t, map[string]string{"f": "data"}, map[string]string{"f": "data"})
	state(t, c, "data", stateIndexed)
	drain(c)
	state(t, c, "data", stateVerified)
	p := filepath.Join(c.sources[0].root, "f")
	os.WriteFile(p, []byte("DATA"), 0o600)
	os.Chtimes(p, time.Now(), time.Now().Add(time.Hour))
	state(t, c, "data", stateIndexed)
	drain(c)
	state(t, c, "data", stateBroken)

	c = library(t, map[string]string{"f": "data"}, map[string]string{"f": "data"})
	c.State(context.Background(), of("data"))
	drain(c)
	os.Remove(filepath.Join(c.sources[0].root, "f"))
	state(t, c, "data", stateIndexed)
}

func TestSymlinkIsNotACopy(t *testing.T) {
	c := library(t, map[string]string{"real": "data"}, map[string]string{"link": "data"})
	os.Symlink(filepath.Join(c.sources[0].root, "real"), filepath.Join(c.sources[0].root, "link"))
	c.State(context.Background(), of("data"))
	drain(c)
	state(t, c, "data", stateBroken)
}

func TestCheckEndpoint(t *testing.T) {
	h, _, _, token := setup(t)
	call := func(auth, body string) (int, string) {
		r := httptest.NewRequest("POST", "/v1/check", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		h.DeviceHandler().ServeHTTP(w, r)
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	good := `{"files":[{"sha256":"` + of("data").SHA256 + `","size":4},{"sha256":"` + of("new").SHA256 + `","size":3}]}`
	if code, _ := call("wrong", good); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	if code, _ := call(token, good); code != http.StatusServiceUnavailable {
		t.Fatal(code)
	}
	h.checker = library(t, map[string]string{"secret/name": "data"}, map[string]string{"secret/name": "data"})
	if code, body := call(token, good); code != 200 || body != `{"galleryDisk":"gallery","states":["indexed","unknown"]}` {
		t.Fatal(code, body)
	}
	for _, bad := range []string{`{}`, `{"files":[{"sha256":"zz","size":1}]}`} {
		if code, _ := call(token, bad); code != 400 {
			t.Fatal(bad, code)
		}
	}
	// other copies are reported beside the states, which stay what they were
	report := filepath.Join(t.TempDir(), "r.json")
	os.WriteFile(report, []byte(`{"version":1,"replica":"spare","checkedAt":50,"files":[["`+of("data").SHA256+`",4,40]]}`), 0o600)
	h.replicas, _ = parseReplicas("spare=" + report + ",other=" + report + ".none")
	want := `{"galleryDisk":"gallery","replicas":[{"name":"spare","checkedAt":50,"verifiedAt":[40,0]},{"name":"other","checkedAt":0}],"states":["indexed","unknown"]}`
	if code, body := call(token, good); code != 200 || body != want {
		t.Fatal(code, body)
	}
	h.replicas = nil
	limited := false
	for i := 0; i < checkBurst+5; i++ {
		if code, _ := call(token, good); code == http.StatusTooManyRequests {
			limited = true
		}
	}
	if !limited {
		t.Fatal("no rate limit")
	}
}
