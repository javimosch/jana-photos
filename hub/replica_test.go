package hub

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestReplicaSkips(t *testing.T) {
	all, _ := parseReplicas("spare=/none,attic=/none2")
	for _, bad := range []string{"spare", "spare=image", "other=video", "spare=video,spare=video"} {
		again, _ := parseReplicas("spare=/none")
		if parseSkips(bad, again) == nil {
			t.Fatal("accepted", bad)
		}
	}
	if err := parseSkips("spare=video", all); err != nil {
		t.Fatal(err)
	}
	if a, b := all[0].lookup(nil), all[1].lookup(nil); len(a.Skips) != 1 || a.Skips[0] != "video" || b.Skips != nil {
		t.Fatal(a, b)
	}
	if !all[0].skipsVideoAt("bob-camera/x/A.MP4") || all[0].skipsVideoAt("a/b.jpg") || all[1].skipsVideoAt("a/b.mp4") {
		t.Fatal("which files are skipped")
	}
}

func TestReplicaReport(t *testing.T) {
	p := filepath.Join(t.TempDir(), "spare.json")
	all, err := parseReplicas("spare=" + p)
	if err != nil || len(all) != 1 {
		t.Fatal(all, err)
	}
	r := all[0]
	ask := []content{of("one"), of("two"), {of("one").SHA256, 99}}
	want := func(at int64, files ...int64) {
		t.Helper()
		got := r.lookup(ask)
		if got.Name != "spare" || got.CheckedAt != at || !reflect.DeepEqual(got.VerifiedAt, files) {
			t.Fatalf("got %+v, want %d %v", got, at, files)
		}
	}
	put := func(body string) {
		t.Helper()
		if err := os.WriteFile(p+".new", []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".new", p); err != nil {
			t.Fatal(err)
		}
	}
	report := func(name string, checked int, c content, at int) string {
		return fmt.Sprintf(`{"version":1,"replica":%q,"checkedAt":%d,"files":[[%q,%d,%d]]}`, name, checked, c.SHA256, c.Size, at)
	}
	want(0) // not there yet
	put(report("spare", 100, of("one"), 90))
	want(100, 90, 0, 0) // the same hash with another size is not the same content
	put(report("spare", 200, of("two"), 190))
	want(200, 0, 190, 0)
	for _, bad := range []string{"{", report("other", 300, of("one"), 1), report("spare", 0, of("one"), 1),
		report("spare", 300, of("one"), 0), report("spare", 300, content{"zz", 3}, 1),
		`{"version":2,"replica":"spare","checkedAt":1,"files":[]}`} {
		put(report("spare", 200, of("two"), 190))
		want(200, 0, 190, 0)
		put(bad)
		want(0)
		want(0)
	}
	put(report("spare", 400, of("one"), 5))
	want(400, 5, 0, 0)
	os.Remove(p)
	want(0) // gone: nothing is remembered
	for _, spec := range []string{"x", "=p", "a=", "a=1,a=2", "Bad Name=p", "a=1,b=1,c=1,d=1,e=1"} {
		if _, err := parseReplicas(spec); err == nil {
			t.Fatal("accepted", spec)
		}
	}
}
