package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestEnrolment(t *testing.T) {
	h, _, _, _ := setup(t)
	call := func(handler http.Handler, method, path, body string) (int, string) {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, strings.TrimSpace(w.Body.String())
	}
	if code, _ := call(h.DeviceHandler(), "POST", "/v1/enrol", `{}`); code != 404 {
		t.Fatal("enrolment must be off unless configured", code)
	}
	for _, bad := range []string{"", "http://h", "https://", "https://u@h", "https://h/p", "https://h?x=1"} {
		if _, err := NewEnrolment(h.store, bad, "ab"); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	pin := strings.Repeat("a", 64)
	e, err := NewEnrolment(h.store, "https://gallery.example:8443", pin)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	e.now = func() time.Time { return now }
	h.enrol = e

	issue := func(account string) (id, code string) {
		t.Helper()
		status, body := call(h.EnrolHandler(), "POST", "/accounts/"+account+"/codes", "")
		var out struct{ ID, Link string }
		if status != 200 || json.Unmarshal([]byte(body), &out) != nil {
			t.Fatal(status, body)
		}
		u, err := url.Parse(out.Link)
		q := u.Query()
		if err != nil || u.Scheme != "janabackups" || u.Host != "setup" || q.Get("v") != "1" || q.Get("pin") != pin ||
			q.Get("server") != "https://gallery.example:8443" || len(q.Get("code")) != 32 {
			t.Fatal(out.Link)
		}
		return out.ID, q.Get("code")
	}
	state := func(account, id, want string) {
		t.Helper()
		status, body := call(h.EnrolHandler(), "GET", "/accounts/"+account+"/codes/"+id, "")
		if !strings.Contains(body, want) {
			t.Fatal(status, body, "want", want)
		}
	}
	redeem := func(code, token string) (int, string) {
		now = now.Add(2 * time.Second) // stay inside the rate limit
		return call(h.DeviceHandler(), "POST", "/v1/enrol", `{"code":"`+code+`","tokenHash":"`+hashToken(token)+`"}`)
	}

	oldID, oldCode := issue("bob")
	id, code := issue("bob") // replaces the first
	if status, _ := redeem(oldCode, "t0"); status != 403 {
		t.Fatal("a replaced code worked", status)
	}
	state("bob", oldID, "no such code")
	state("bob", id, `"live"`)
	state("alice", id, "no such code") // another account cannot ask about it
	if status, body := redeem(code, "phone-token"); status != 200 || body != `{"device":"bob-phone"}` {
		t.Fatal(status, body)
	}
	if name, ok := h.store.Authenticate("phone-token"); !ok || name != "bob-phone" {
		t.Fatal("the phone's own token does not work", name, ok)
	}
	state("bob", id, `"used"`)
	if status, body := redeem(code, "phone-token"); status != 200 || body != `{"device":"bob-phone"}` {
		t.Fatal("retry after a lost reply", status, body)
	}
	if status, _ := redeem(code, "thief-token"); status != 403 {
		t.Fatal("a used code connected a second phone", status)
	}
	if _, ok := h.store.Authenticate("thief-token"); ok {
		t.Fatal("thief registered")
	}

	_, code = issue("bob")
	if status, body := redeem(code, "second"); status != 200 || body != `{"device":"bob-phone-2"}` {
		t.Fatal(status, body)
	}
	_, code = issue("bob")
	if status, _ := redeem(code, "second"); status != 403 {
		t.Fatal("one token, two devices", status)
	}
	id, code = issue("bob")
	now = now.Add(codeLife)
	if status, _ := redeem(code, "late"); status != 403 {
		t.Fatal("expired code worked", status)
	}
	state("bob", id, `"expired"`)

	// the gallery's socket does nothing else
	for _, r := range [][2]string{{"GET", "/devices"}, {"DELETE", "/devices/bob-phone"}, {"POST", "/devices/bob-phone/commands"},
		{"POST", "/devices/zz"}, {"DELETE", "/accounts/bob/phones"}} {
		if status, _ := call(h.EnrolHandler(), r[0], r[1], ""); status != 404 && status != 405 {
			t.Fatal(r, status)
		}
	}
	for _, bad := range []string{"BOB", "bob-phone", "1a", strings.Repeat("a", 17)} {
		if status, _ := call(h.EnrolHandler(), "POST", "/accounts/"+bad+"/codes", ""); status != 400 {
			t.Fatal(bad, status)
		}
	}
	status, body := call(h.EnrolHandler(), "GET", "/accounts/bob/phones", "")
	if status != 200 || !strings.Contains(body, `"bob-phone-2"`) || strings.Contains(body, "tokenHash") || strings.Contains(body, "alice-") {
		t.Fatal(status, body)
	}
	for i := 3; i <= maxAccountPhones; i++ {
		_, code = issue("bob")
		if status, _ := redeem(code, "t"+strings.Repeat("x", i)); status != 200 {
			t.Fatal(i, status)
		}
	}
	if status, _ := call(h.EnrolHandler(), "POST", "/accounts/bob/codes", ""); status != 409 {
		t.Fatal("no phone limit", status)
	}
	limited := false
	for i := 0; i < enrolBurst+5; i++ { // no time passes
		if status, _ := call(h.DeviceHandler(), "POST", "/v1/enrol", `{"code":"x","tokenHash":"`+hashToken("g")+`"}`); status == 429 {
			limited = true
		}
	}
	if !limited {
		t.Fatal("guessing is not rate limited")
	}
	reopened, err := OpenStore(strings.TrimSuffix(h.store.path, "/state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if name, ok := reopened.Authenticate("phone-token"); !ok || name != "bob-phone" {
		t.Fatal("enrolment not saved")
	}
}
