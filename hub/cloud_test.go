package hub

import (
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCloudProxy(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "jbc") // socket paths must be short
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	socket := filepath.Join(dir, "g.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var got []string
	release := make(chan struct{})
	gallery := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		got = append(got, fmt.Sprintf("%s %s account=%s range=%s auth=%s cookie=%s", r.Method, r.URL.String(), strings.Join(r.Header["X-Account"], ","),
			r.Header.Get("Range"), r.Header.Get("Authorization"), r.Header.Get("Cookie")))
		mu.Unlock()
		if b, _ := io.ReadAll(r.Body); strings.Contains(string(b), "held") {
			w.WriteHeader(409)
			return
		}
		if strings.Contains(r.URL.String(), "slow") {
			<-release
		}
		if strings.HasSuffix(r.URL.Path, strings.Repeat("e", 64)) {
			http.Redirect(w, r, "/elsewhere", 302)
			return
		}
		w.Header().Set("Set-Cookie", "x=1")
		w.Header().Set("Content-Type", "image/jpeg")
		io.WriteString(w, "picture")
	})}
	go gallery.Serve(l)
	defer gallery.Close()

	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	token, err := store.AddDevice("bob-phone")
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(store)
	srv := httptest.NewServer(hub.DeviceHandler())
	defer srv.Close()
	ask := func(method, path, bearer string, header ...string) (int, string, http.Header) {
		r, _ := http.NewRequest(method, srv.URL+path, nil)
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		for i := 0; i+1 < len(header); i += 2 {
			r.Header.Set(header[i], header[i+1])
		}
		res, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Error(err)
			return 0, "", nil
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b), res.Header
	}
	sha := strings.Repeat("a", 64)
	if code, _, _ := ask("GET", "/v1/cloud/list", token); code != 404 {
		t.Fatal("without -gallery-socket:", code)
	}
	hub.gallery = galleryClient(socket)
	for _, bearer := range []string{"", "nonsense"} {
		if code, _, _ := ask("GET", "/v1/cloud/list", bearer); code != 401 {
			t.Fatal("no token:", code)
		}
	}
	// the account comes from the token; what the phone says about it is dropped
	code, body, h := ask("GET", "/v1/cloud/list?scope=mine&kind=all&sort=newest&account=alice&x=1", token, "X-Account", "alice", "Cookie", "s=1", "Range", "bytes=0-1")
	if code != 200 || body != "picture" || h.Get("Set-Cookie") != "" || h.Get("Cache-Control") != "private, no-store" {
		t.Fatal(code, body, h)
	}
	ask("GET", "/v1/cloud/file/"+sha, token, "Range", "bytes=5-9")
	want := []string{"GET http://gallery/app/list?kind=all&scope=mine&sort=newest account=bob range= auth= cookie=",
		"GET http://gallery/app/file/" + sha + " account=bob range=bytes=5-9 auth= cookie="}
	for i := range want {
		want[i] = strings.Replace(want[i], "http://gallery", "", 1)
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("gallery saw:\n%s", strings.Join(got, "\n"))
	}
	got = nil
	for _, p := range []string{"/v1/cloud/browse", "/v1/cloud/file/abc", "/v1/cloud/file/..%2f..%2fapi", "/v1/cloud/list/" + sha, "/v1/cloud/download/" + sha} {
		if code, _, _ := ask("GET", p, token); code != 404 {
			t.Fatal(p, code)
		}
	}
	for _, m := range []string{"POST", "DELETE", "PUT"} {
		if code, _, _ := ask(m, "/v1/cloud/file/"+sha, token); code < 400 {
			t.Fatal(m, code)
		}
	}
	for _, p := range []string{"/v1/cloud/list", "/v1/cloud/erase", "/v1/cloud/delete", "/v1/cloud/thumb"} {
		if code, _, _ := ask("POST", p, token); code < 400 {
			t.Fatal("POST", p, code)
		}
	}
	if len(got) != 0 {
		t.Fatal("refused requests reached the gallery:", got)
	}
	// Trash and restore: the only changes, with the account from the token
	post := func(path, bearer, body string) int {
		r, _ := http.NewRequest("POST", srv.URL+path, strings.NewReader(body))
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		r.Header.Set("X-Account", "alice")
		r.Header.Set("Content-Type", "text/plain")
		res, err := http.DefaultTransport.RoundTrip(r)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for _, bad := range []string{"", "not json", `{"a":"` + strings.Repeat("x", cloudBody) + `"}`} {
		if code := post("/v1/cloud/trash", token, bad); code != 400 {
			t.Fatal("body", len(bad), code)
		}
	}
	if code := post("/v1/cloud/trash", "", "{}"); code != 401 || len(got) != 0 {
		t.Fatal(code, got)
	}
	for _, what := range []string{"trash", "restore"} {
		if code := post("/v1/cloud/"+what, token, `{"items":[]}`); code != 200 {
			t.Fatal(what, code)
		}
	}
	ask("GET", "/v1/cloud/trash", token)
	if strings.Join(got, "\n") != "POST /app/trash account=bob range= auth= cookie=\nPOST /app/restore account=bob range= auth= cookie=\nGET /app/trash account=bob range= auth= cookie=" {
		t.Fatalf("gallery saw:\n%s", strings.Join(got, "\n"))
	}
	got = nil
	// "it is being deleted" must reach the phone as itself
	if code := post("/v1/cloud/restore", token, `{"items":["held"]}`); code != 409 {
		t.Fatal("409 was not passed on:", code)
	}
	got = nil
	if code, _, _ := ask("GET", "/v1/cloud/thumb/"+strings.Repeat("e", 64), token); code != 502 || len(got) != 1 {
		t.Fatal("a redirect must not be followed:", code, got)
	}
	// at most cloudInFlight at once for a phone
	var wg sync.WaitGroup
	for i := 0; i < cloudInFlight; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); ask("GET", "/v1/cloud/list?scope=slow", token) }()
	}
	for i := 0; i < 200; i++ {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n == cloudInFlight+1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _, _ := ask("GET", "/v1/cloud/list", token); code != 429 {
		t.Fatal("limit:", code)
	}
	close(release)
	wg.Wait()
	if code, _, _ := ask("GET", "/v1/cloud/list", token); code != 200 {
		t.Fatal("after the others finished:", code)
	}
	gallery.Close()
	if code, _, _ := ask("GET", "/v1/cloud/thumb/"+sha, token); code != 502 {
		t.Fatal("gallery down:", code)
	}
}
