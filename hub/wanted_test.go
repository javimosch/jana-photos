package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWanted(t *testing.T) {
	h, _, _, token := setup(t)
	files := map[string]string{"old/a.jpg": "have", "old/b.jpg": "lacks", "old/.hidden.jpg": "dot"}
	h.checker = library(t, files, files)
	seen, err := OpenSeen(filepath.Join(t.TempDir(), "seen.db"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1_000_000, 0)
	seen.now = func() time.Time { return now }
	h.seen = seen
	report := filepath.Join(t.TempDir(), "m.json")
	h.replicas, _ = parseReplicas("spare=" + report + ",attic=" + report + ".none")

	ask := []string{"have", "lacks", "dot", "not in the gallery"}
	var body []string
	for _, s := range ask {
		body = append(body, fmt.Sprintf(`{"sha256":%q,"size":%d}`, of(s).SHA256, len(s)))
	}
	check := func() {
		r := httptest.NewRequest("POST", "/v1/check", strings.NewReader(`{"files":[`+strings.Join(body, ",")+`]}`))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.DeviceHandler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	check()
	drain(h.checker)
	check()
	device := ""
	for _, d := range []string{"alice-phone", "alice-test"} {
		if got, _ := seen.Recent(context.Background(), d, time.Unix(0, 0)); len(got) > 0 {
			device = d
			if len(got) != 3 {
				t.Fatal("only what the gallery has is recorded", got)
			}
		}
	}
	if device == "" {
		for d := range h.store.devices {
			device = d
		}
		t.Fatal("nothing recorded for", device)
	}
	want := func(replica string) (*Wanted, error) {
		return h.wanted(context.Background(), device, replica, now.Add(-24*time.Hour))
	}
	if _, err := want("spare"); err == nil || !strings.Contains(err.Error(), "not known") {
		t.Fatal("no report must not mean everything is missing", err)
	}
	os.WriteFile(report, []byte(`{"version":1,"replica":"spare","checkedAt":50,"files":[["`+of("have").SHA256+`",4,40]]}`), 0o600)
	w, err := want("spare")
	if err != nil {
		t.Fatal(err)
	}
	// "dot" exists only under a hidden name: counted apart, never listed
	if w.Seen != 3 || w.OnReplica != 1 || w.NotListed != 1 || len(w.Files) != 1 || w.Bytes != 5 || w.Files[0].Paths[0] != "old/b.jpg" {
		b, _ := json.Marshal(w)
		t.Fatal(string(b))
	}
	for _, bad := range []string{"nope", "attic"} {
		if _, err := want(bad); err == nil {
			t.Fatal(bad)
		}
	}
	if other, _ := h.wanted(context.Background(), "bob-phone", "spare", time.Unix(0, 0)); other.Seen != 0 {
		t.Fatal("another device's files", other)
	}
	// a file no longer on the phone drops out once it has not been asked about
	now = now.Add(8 * 24 * time.Hour)
	if w, _ := want("spare"); w.Seen != 0 {
		t.Fatal(w)
	}
	check()
	if w, _ := want("spare"); w.Seen != 3 {
		t.Fatal("asked again", w)
	}
	// recording failing must not break the phone's check
	seen.db.Close()
	check()
	for _, p := range []string{"", "/etc/passwd", "a/../b", "a/.x", "a\tb", "a\nb", "a//b"} {
		if plainPath(p) {
			t.Fatalf("accepted %q", p)
		}
	}
}
