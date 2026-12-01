package gallery

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// Smoke test of index on dummy files: preview, create, rescan, exclusions, removal.
func TestIndexSmoke(t *testing.T) {
	dir := t.TempDir()
	media, dbFile := filepath.Join(dir, "media"), filepath.Join(dir, "gallery #1.db")
	put := func(rel, content string) {
		full := filepath.Join(media, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(want int, extra ...string) indexReport {
		t.Helper()
		var out, errOut bytes.Buffer
		code := runIndex(append([]string{"-media", media, "-db", dbFile}, extra...), &out, &errOut)
		if code != want {
			t.Fatalf("exit %d, want %d: %s%s", code, want, errOut.String(), out.String())
		}
		var rep indexReport
		if out.Len() > 0 {
			if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
		}
		return rep
	}
	same := func(what string, got, want int) {
		t.Helper()
		if got != want {
			t.Fatalf("%s: %d, want %d", what, got, want)
		}
	}
	put("alice/2024-01/a.jpg", "one")
	put("alice/2024-01/b.MP4", "two")
	put("private/c.jpg", "three")
	put("alice/notes.txt", "no")
	put(".hidden/d.jpg", "no")
	if err := os.Symlink("a.jpg", filepath.Join(media, "alice/2024-01/link.jpg")); err != nil {
		t.Fatal(err)
	}

	p := run(0, "-exclude", "private/")
	same("preview new", len(p.New), 2)
	if _, err := os.Stat(dbFile); !os.IsNotExist(err) {
		t.Fatal("a preview created the database")
	}
	a := run(0, "-apply", "-exclude", "private/")
	same("added", len(a.New), 2)
	db, err := OpenDB(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	s, err := db.GetStats()
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	same("gallery files", s.TotalFiles, 2)

	again := run(0, "-apply") // the exclusion is remembered
	same("added again", len(again.New), 0)
	same("unchanged", again.Unchanged, 2)

	put("alice/2024-01/a.jpg", "other content")
	if err := os.Rename(filepath.Join(media, "alice/2024-01/b.MP4"), filepath.Join(dir, "away.mp4")); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(dbFile)
	run(0, "-remove-missing") // still a preview
	if after, _ := os.ReadFile(dbFile); !bytes.Equal(before, after) {
		t.Fatal("a preview changed the database")
	}
	r := run(0, "-apply")
	same("changed", len(r.Changed), 1)
	same("missing kept", len(r.Missing), 1)
	same("removed by default", len(r.Removed), 0)
	same("rows after", run(0).Rows, 2)
	r = run(0, "-apply", "-remove-missing")
	same("removed on request", len(r.Removed), 1)
	same("rows after removal", run(0).Rows, 1)

	// an empty folder in the media's place, as an unmounted disk leaves it
	if err := os.Rename(media, filepath.Join(dir, "unplugged")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(media, 0o755); err != nil {
		t.Fatal(err)
	}
	run(90, "-apply", "-remove-missing")
	same("rows kept", run(0).Rows, 1)
	run(80, "-exclude", "../x")
}
