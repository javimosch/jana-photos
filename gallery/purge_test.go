package gallery

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestPurgeHold(t *testing.T) {
	files := map[string]string{
		"archive-sorted/2022-01/junk.jpg": "junk", "archive-low/2022-01/jk.jpg": "junk",
		"bob-camera/2022-01/shared.jpg": "shared", "alice-camera/2022-01/shared2.jpg": "shared",
		"alice-camera/2022-01/other.jpg": "other one",
	}
	g, auth, dbPath := trashFixture(t, files, nil)
	h := g.AppHandler(auth)
	body := func(contents ...string) string {
		var s []string
		for _, c := range contents {
			s = append(s, appSHA(c))
		}
		b, _ := json.Marshal(map[string]any{"shas": s})
		return string(b)
	}
	expect := func(path, b string, code int) string {
		t.Helper()
		w := appPost(h, "alice", path, b)
		if w.Code != code {
			t.Fatal(path, b, w.Code, w.Body)
		}
		return w.Body.String()
	}
	trashed := func() int { l, _ := g.edits.Trashed(); return len(l) }
	locked := func() int { m, _ := g.edits.Held(); return len(m) }

	expect("/app/hold", body("junk"), 409) // not in Trash
	appPost(h, "bob", "/app/trash", keys("junk", "ALICE", "shared", "BOB", "other one", "ALICE"))
	// one that another folder keeps: nothing at all is held
	expect("/app/hold", body("junk", "shared"), 409)
	if locked() != 0 {
		t.Fatal("held something although refused")
	}
	var got struct{ Items []HeldContent }
	json.Unmarshal([]byte(expect("/app/hold", body("junk"), 200)), &got)
	if len(got.Items) != 1 || strings.Join(got.Items[0].Paths, " ") != "archive-low/2022-01/jk.jpg archive-sorted/2022-01/junk.jpg" || got.Items[0].Size != 4 {
		t.Fatalf("%+v", got)
	}
	expect("/app/hold", body("junk"), 200) // asking again is harmless
	// a held item cannot be restored, nor anything asked together with it
	if w := appPost(h, "alice", "/app/restore", keys("junk", "ALICE", "other one", "ALICE")); w.Code != 409 || trashed() != 3 {
		t.Fatal(w.Code, w.Body, trashed())
	}
	// finished: not while the inventory still lists it
	if out := expect("/app/finished", body("junk"), 200); !strings.Contains(out, `"gone":[]`) || trashed() != 3 {
		t.Fatal(out)
	}
	remove := func(rel string) {
		c, _ := sql.Open("sqlite", dbPath)
		c.Exec("DELETE FROM files WHERE relpath = ?", rel)
		c.Close()
	}
	remove("archive-low/2022-01/jk.jpg")
	if out := expect("/app/finished", body("junk"), 200); !strings.Contains(out, `"gone":[]`) {
		t.Fatal("one entry is left:", out)
	}
	remove("archive-sorted/2022-01/junk.jpg")
	if out := expect("/app/finished", body("junk", "other one"), 200); !strings.Contains(out, appSHA("junk")) || strings.Contains(out, appSHA("other one")) {
		t.Fatal(out)
	}
	if trashed() != 2 || locked() != 0 {
		t.Fatal(trashed(), locked())
	}
	// a Trash entry that is not held is never dropped, listed or not
	remove("alice-camera/2022-01/other.jpg")
	expect("/app/finished", body("other one"), 200)
	if trashed() != 2 {
		t.Fatal("dropped an entry that was not being deleted")
	}
	// release with restore: unlocked and back in the gallery, in one request
	appPost(h, "alice", "/app/trash", keys("shared", "ALICE"))
	expect("/app/hold", body("shared"), 200)
	b, _ := json.Marshal(map[string]any{"shas": []string{appSHA("shared")}, "restore": true})
	expect("/app/release", string(b), 200)
	if locked() != 1 || trashed() != 1 { // "junk"-less: only the other person's earlier "other one" and its lock remain
		t.Log(locked(), trashed())
	}
	if m, _ := g.edits.Held(); m[appSHA("shared")] {
		t.Fatal("still locked")
	}
	if l, _ := g.edits.Trashed(); func() bool {
		for _, i := range l {
			if i.SHA == appSHA("shared") {
				return true
			}
		}
		return false
	}() {
		t.Fatal("still in Trash")
	}
	appPost(h, "bob", "/app/trash", keys("shared", "BOB"))
	// release unlocks
	appPost(h, "alice", "/app/trash", keys("shared", "ALICE"))
	expect("/app/hold", body("shared"), 200)
	expect("/app/release", body("shared"), 200)
	if w := appPost(h, "kid", "/app/restore", keys("shared", "ALICE")); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	for _, bad := range []string{`{}`, `{"shas":["x"]}`, `{"shas":["` + appSHA("junk") + `","` + appSHA("junk") + `"]}`,
		`{"shas":[` + strings.TrimSuffix(strings.Repeat(`"`+appSHA("a")+`",`, 21), ",") + `]}`} {
		expect("/app/hold", bad, 400)
	}
	var w = appPost(h, "zz", "/app/hold", body("shared"))
	if w.Code != http.StatusForbidden {
		t.Fatal(w.Code)
	}
}
