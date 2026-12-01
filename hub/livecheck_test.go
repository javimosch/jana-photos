package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiveCheck(t *testing.T) {
	h, _, _, token := setup(t)
	files := map[string]string{"a/good": "good content", "a/rot": "rotten bytes", "a/gone": "gone content", "a/short": "short content",
		"a/twin1": "twin content", "a/twin2": "twin content", "a/link": "link content"}
	h.checker = library(t, files, files)
	root := h.checker.sources[0].root
	os.WriteFile(filepath.Join(root, "a/rot"), []byte("rottXn bytes"), 0o600) // same size, other content
	os.Remove(filepath.Join(root, "a/gone"))
	os.WriteFile(filepath.Join(root, "a/short"), []byte("short"), 0o600)
	os.Remove(filepath.Join(root, "a/twin1"))
	os.Remove(filepath.Join(root, "a/link"))
	os.Symlink(filepath.Join(root, "a/good"), filepath.Join(root, "a/link"))
	gallery := func(body string, full bool) string {
		s, d := h.checker.checkGallery(context.Background(), of(body), full)
		if d == "" {
			t.Fatal("no detail", body)
		}
		return s
	}
	for body, want := range map[string][2]string{"good content": {"found", "found"}, "rotten bytes": {"found", "different"},
		"gone content": {"missing", "missing"}, "short content": {"different", "different"}, "twin content": {"found", "found"},
		"never listed": {"missing", "missing"}, "link content": {"unknown", "unknown"}} {
		if q, f := gallery(body, false), gallery(body, true); q != want[0] || f != want[1] {
			t.Errorf("%q: quick %s full %s, want %v", body, q, f, want)
		}
	}
	h.checker.guard = &Guard{Marker: filepath.Join(root, "no-such-marker")}
	if s := gallery("good content", false); s != "unknown" {
		t.Fatal("a missing disk is not a missing file", s)
	}
	h.checker.guard = nil

	// the other disk: its command gets only validated arguments, and bad answers are "unknown"
	dir := t.TempDir()
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700)
		return p
	}
	echo := script("ok", `printf '{"status":"found","detail":"%s %s %s"}' "$1" "$2" "$3"`)
	k := of("good content")
	if s, d := checkRemote(context.Background(), echo, k, true); s != "found" || d != "full "+k.SHA256+" 12" {
		t.Fatal(s, d)
	}
	for _, bad := range []string{script("fail", "exit 75"), script("junk", "echo hello"), script("lie", `echo '{"status":"safe"}'`),
		script("flood", "head -c 100000 /dev/zero"), filepath.Join(dir, "absent")} {
		if s, _ := checkRemote(context.Background(), bad, k, false); s != "unknown" {
			t.Fatal(bad, s)
		}
	}
	var err error
	if h.liveChecks, err = parseLiveChecks("spare=" + echo); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"x", "gallery=/a", "a=relative", "a=/x,a=/y", "A=/x"} {
		if _, err := parseLiveChecks(bad); err == nil {
			t.Fatal(bad)
		}
	}
	call := func(auth, body string) (int, liveResult) {
		r := httptest.NewRequest("POST", "/v1/item-check", strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+auth)
		w := httptest.NewRecorder()
		h.DeviceHandler().ServeHTTP(w, r)
		var out liveResult
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	ask := func(disk string) string {
		return `{"sha256":"` + k.SHA256 + `","size":12,"disk":"` + disk + `","full":true}`
	}
	if code, _ := call("wrong", ask("gallery")); code != http.StatusUnauthorized {
		t.Fatal(code)
	}
	for disk, want := range map[string]string{"gallery": "found", "spare": "found", "attic": "unknown"} {
		if code, out := call(token, ask(disk)); code != 200 || out.Status != want || out.Disk != disk || !out.Full || out.At == 0 {
			t.Fatal(disk, code, out)
		}
	}
	for _, bad := range []string{"{}", strings.Replace(ask("gallery"), k.SHA256, "zz", 1), strings.Replace(ask("gallery"), `:12`, `:0`, 1), ask("../x")} {
		if code, _ := call(token, bad); code != 400 {
			t.Fatal(bad, code)
		}
	}
}

// A file that cannot leave memory must never pass a full check.
func TestNoFullProofFromMemory(t *testing.T) {
	dir, err := os.MkdirTemp("/dev/shm", "mb-live-")
	if err != nil {
		t.Skip("no tmpfs at /dev/shm")
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "f")
	os.WriteFile(p, []byte(strings.Repeat("x", 100000)), 0o600)
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := dropCache(f, 100000); err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatal(err)
	}
}
