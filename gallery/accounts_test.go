package gallery

import (
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeHub stands in for the hub's setup socket and records what it is asked.
func fakeHub(t *testing.T) (string, func() []string) {
	sock := filepath.Join(t.TempDir(), "enrol.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var seen []string
	s := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path)
		mu.Unlock()
		switch {
		case r.Method == "POST":
			w.Write([]byte(`{"id":"0123456789abcdef","expiresAt":2000000000,"link":"janabackups://setup?v=1&server=https%3A%2F%2Fg.example&pin=` +
				strings.Repeat("ab12", 16) + `&code=` + strings.Repeat("0f9c", 8) + `"}`))
		case strings.HasSuffix(r.URL.Path, "/phones"):
			w.Write([]byte(`[{"name":"alice-phone","connected":true}]`))
		default:
			w.Write([]byte(`{"state":"live","device":""}`))
		}
	})}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return sock, func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
}

func TestAccounts(t *testing.T) {
	a, path, h := testAuth(t) // users alice and bob; alice is the administrator
	sock, asked := fakeHub(t)
	apk := filepath.Join(t.TempDir(), "app.apk")
	os.WriteFile(apk, []byte("APKBYTES"), 0o600)
	a.portal = &Portal{Admin: "alice", HubSocket: sock, APK: apk, Models: func() ([]CaptureModel, error) {
		return []CaptureModel{{Model: "P1", Label: "Phone one", Type: "phone"}, {Model: "C1", Label: "Camera", Type: "camera"}}, nil
	}}
	cookieOf := func(w *httptest.ResponseRecorder) string {
		for _, c := range w.Result().Cookies() {
			return c.Name + "=" + c.Value
		}
		return ""
	}
	login := func(user, pass string) string {
		return cookieOf(signIn(h, "10.1.1.1", user, pass))
	}
	do := func(cookie, method, url, body string, extra ...string) (int, string) {
		headers := map[string]string{"Cookie": cookie, "X-Forwarded-For": "10.1.1.1"}
		if method == "POST" {
			headers["Content-Type"] = "application/json"
		}
		for i := 0; i+1 < len(extra); i += 2 {
			headers[extra[i]] = extra[i+1]
		}
		w := req(h, method, url, "10.9.0.1", body, headers)
		return w.Code, w.Body.String()
	}
	alice, bob := login("alice", "correct horse"), login("bob", "correct horse")

	// nobody gets in without a session, and the loopback shortcut never reaches these routes
	for _, url := range []string{"/api/accounts", "/api/setup/phones", "/api/setup/info", apkURL, "/auth/password"} {
		if code, _ := do("", "GET", url, ""); code != 401 {
			t.Fatal(url, code)
		}
		if w := req(h, "GET", url, "127.0.0.1", "", nil); w.Body.String() != "SECRET" {
			t.Fatal("loopback must fall through to the ordinary gallery, not the account code:", url, w.Body.String())
		}
	}
	if w := req(h, "POST", "/api/accounts", "127.0.0.1", `{"id":"evil","name":"E"}`, map[string]string{"Content-Type": "application/json"}); w.Body.String() != "SECRET" || a.users["evil"] != "" {
		t.Fatal("loopback created an account")
	}
	if w := req(h, "GET", "/setup", "10.1.1.1", "", nil); w.Code != 303 {
		t.Fatal(w.Code)
	}

	// only the administrator manages accounts
	for _, r := range [][3]string{{"GET", "/api/accounts", ""}, {"POST", "/api/accounts", `{"id":"carol","name":"Carol"}`},
		{"POST", "/api/accounts/models", `{"model":"P1","owner":"bob"}`}, {"GET", "/accounts", ""}} {
		if code, _ := do(bob, r[0], r[1], r[2]); code != 403 {
			t.Fatal("member allowed", r, code)
		}
	}
	// other sites cannot act through a signed-in browser
	for _, extra := range [][]string{{"Origin", "https://evil.example"}, {"Content-Type", "text/plain"}} {
		if code, _ := do(alice, "POST", "/api/accounts", `{"id":"carol","name":"Carol"}`, extra...); code != 403 {
			t.Fatal(extra, code)
		}
		if code, _ := do(alice, "POST", "/api/setup/code", `{}`, extra...); code != 403 {
			t.Fatal(extra, code)
		}
	}
	for _, bad := range []string{`{"id":"a-b","name":"x"}`, `{"id":"Ab","name":"x"}`, `{"id":"","name":"x"}`, `{"id":"ok","name":""}`, `{"id":"ok","name":"<img>"}`} {
		if code, _ := do(alice, "POST", "/api/accounts", bad); code != 400 {
			t.Fatal(bad, code)
		}
	}
	if code, _ := do(alice, "POST", "/api/accounts", `{"id":"bob","name":"Bob"}`); code != 409 {
		t.Fatal("an existing user was replaced", code)
	}
	code, body := do(alice, "POST", "/api/accounts", `{"id":"carol","name":"Carol"}`)
	var made struct{ Password string }
	json.Unmarshal([]byte(body), &made)
	if code != 200 || len(made.Password) != 14 {
		t.Fatal(code, body)
	}
	saved, _ := os.ReadFile(path)
	if strings.Contains(string(saved), made.Password) {
		t.Fatal("the first password was stored in the clear")
	}

	// the first password opens only the way to replace it
	carol := login("carol", made.Password)
	for _, url := range []string{"/setup", "/accounts"} { // pages lead to the password form, not an error
		w := req(h, "GET", url, "10.9.0.1", "", map[string]string{"Cookie": carol, "X-Forwarded-For": "10.1.1.1"})
		if w.Code != 303 || w.Header().Get("Location") != "/account" {
			t.Fatal(url, w.Code, w.Body.String())
		}
	}
	for _, url := range []string{"/api/browse", "/api/setup/info", "/api/setup/phones", "/api/file/x", apkURL} {
		if code, body := do(carol, "GET", url, ""); code != 403 || strings.Contains(body, "SECRET") {
			t.Fatal(url, code, body)
		}
	}
	if code, _ := do(carol, "POST", "/api/setup/code", `{}`); code != 403 {
		t.Fatal(code)
	}
	if w := req(h, "GET", "/", "10.9.0.1", "", map[string]string{"Cookie": carol, "X-Forwarded-For": "10.1.1.1"}); w.Code != 303 || w.Header().Get("Location") != "/account" {
		t.Fatal(w.Code)
	}
	for _, bad := range []string{`{"current":"wrong","new":"a long enough one"}`, `{"current":"` + made.Password + `","new":"short"}`,
		`{"current":"` + made.Password + `","new":"` + made.Password + `"}`} {
		if code, _ := do(carol, "POST", "/auth/password", bad); code == 200 {
			t.Fatal(bad)
		}
	}
	w := req(h, "POST", "/auth/password", "10.9.0.1", `{"current":"`+made.Password+`","new":"carol's own words"}`,
		map[string]string{"Cookie": carol, "Content-Type": "application/json", "X-Forwarded-For": "10.1.1.2"})
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if code, _ := do(carol, "GET", "/api/browse", ""); code != 401 {
		t.Fatal("the old session survived the password change", code)
	}
	if _, body := do(cookieOf(w), "GET", "/api/browse", ""); body != "SECRET" {
		t.Fatal(body)
	}
	if login("carol", made.Password) != "" || login("carol", "carol's own words") == "" {
		t.Fatal("password not replaced")
	}
	if _, body := do(bob, "GET", "/api/browse", ""); body != "SECRET" {
		t.Fatal("others were signed out")
	}

	// a code is always for whoever is signed in
	asked()
	code, body = do(bob, "POST", "/api/setup/code", `{"account":"alice","user":"alice"}`)
	if code != 200 || !strings.Contains(body, `"qr":"data:image/png;base64,`) || !strings.Contains(body, `"pinEnd":"ab12 ab12"`) {
		t.Fatal(code, body)
	}
	do(bob, "GET", "/api/setup/code/0123456789abcdef", "")
	do(bob, "GET", "/api/setup/phones?account=alice", "")
	for _, url := range []string{"/api/setup/code/..%2f..%2falice%2fphones", "/api/setup/code/x/../../alice/phones"} {
		do(bob, "GET", url, "")
	}
	for _, q := range asked() {
		if !strings.Contains(q, " /accounts/bob/") {
			t.Fatal("asked the hub about another account:", q)
		}
	}

	// device links: phones can be assigned, everything else is the administrator's
	for _, bad := range []string{`{"model":"C1","owner":"bob"}`, `{"model":"nope","owner":"bob"}`, `{"model":"P1","owner":"nobody"}`} {
		if code, _ := do(alice, "POST", "/api/accounts/models", bad); code != 400 {
			t.Fatal(bad, code)
		}
	}
	if code, _ := do(alice, "POST", "/api/accounts/models", `{"model":"P1","owner":"bob"}`); code != 200 {
		t.Fatal(code)
	}
	code, body = do(alice, "GET", "/api/accounts", "")
	if code != 200 || !strings.Contains(body, `{"model":"P1","label":"Phone one","type":"phone","owner":"bob","fixed":false}`) ||
		!strings.Contains(body, `"type":"camera","owner":"alice","fixed":true`) || strings.Contains(body, "$2a$") {
		t.Fatal(code, body)
	}
	// nothing removes an account or a phone
	for _, url := range []string{"/api/accounts", "/api/accounts/carol", "/api/setup/phones"} {
		do(alice, "DELETE", url, "")
	}
	if a.users["carol"] == "" {
		t.Fatal("removed")
	}
	for _, q := range asked() {
		if strings.HasPrefix(q, "DELETE") {
			t.Fatal(q)
		}
	}
	if code, body := do(bob, "GET", apkURL, ""); code != 200 || body != "APKBYTES" {
		t.Fatal(code, body)
	}

	// what is saved survives a restart, and the command line keeps the extra fields
	if err := setPassword(path, "bob", "set from the shell"); err != nil {
		t.Fatal(err)
	}
	again, err := NewAuth(path, "", "")
	if err != nil || again.modelOwners["P1"] != "bob" || again.accounts["carol"] == nil || again.accounts["carol"].MustChange {
		t.Fatal(err, again.modelOwners, again.accounts)
	}
	draft := filepath.Join(t.TempDir(), "d.json")
	os.WriteFile(draft, []byte(`{"accounts":[{"id":"alice","name":"Alice A","captureDevices":["P1"]},{"id":"ghost","name":"G","captureDevices":["P2"]}]}`), 0o600)
	var said strings.Builder
	if err := handleAccountsImport([]string{path, draft}, &said); err != nil {
		t.Fatal(err)
	}
	f, _ := readAuthFile(path)
	if f.ModelOwners["P1"] != "alice" || f.ModelOwners["P2"] != "" || f.Users["ghost"] != "" || f.Accounts["alice"].Name != "Alice A" {
		t.Fatal(f.ModelOwners, said.String())
	}

	// without -admin there are no account or setup pages
	a.portal = nil
	if _, body := do(login("alice", "correct horse"), "GET", "/api/accounts", ""); body != "SECRET" {
		t.Fatal(body)
	}
}
