package hub

import (
	"bufio"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

type phone struct {
	t *testing.T
	c net.Conn
	r *bufio.Reader
}

func dial(t *testing.T, addr, token string) (*phone, string) {
	c, err := tls.Dial("tcp", addr, &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte("GET /ws HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: abc\r\nAuthorization: Bearer " + token + "\r\n\r\n"))
	r := bufio.NewReader(c)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &phone{t, c, r}, res.Status
}

func (p *phone) send(s string) {
	f := []byte{0x81}
	if len(s) < 126 {
		f = append(f, 0x80|byte(len(s)))
	} else {
		f = binary.BigEndian.AppendUint16(append(f, 0x80|126), uint16(len(s)))
	}
	p.c.Write(append(append(f, 0, 0, 0, 0), s...)) // zero mask
}

func (p *phone) next() message {
	h := make([]byte, 2)
	read := func(b []byte) {
		for n := 0; n < len(b); {
			m, err := p.r.Read(b[n:])
			if err != nil {
				p.t.Fatal(err)
			}
			n += m
		}
	}
	read(h)
	n := int(h[1])
	if n == 126 {
		x := make([]byte, 2)
		read(x)
		n = int(binary.BigEndian.Uint16(x))
	}
	b := make([]byte, n)
	read(b)
	var m message
	if err := json.Unmarshal(b, &m); err != nil {
		p.t.Fatal(err)
	}
	return m
}

func setup(t *testing.T) (*Hub, string, string, string) {
	dir := t.TempDir()
	st, err := OpenStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	token, err := st.AddDevice("alice-phone")
	if err != nil {
		t.Fatal(err)
	}
	h := NewHub(st)
	var open sync.WaitGroup
	inner := h.DeviceHandler()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Done()
		inner.ServeHTTP(w, r)
	}))
	// Close does not wait for hijacked connections, which still save state when they
	// end. Runs after the phones are closed and before TempDir is removed.
	t.Cleanup(func() { srv.Close(); open.Wait() })
	return h, dir, strings.TrimPrefix(srv.URL, "https://"), token
}

func connect(t *testing.T, addr, token string) *phone {
	p, status := dial(t, addr, token)
	if !strings.HasPrefix(status, "101") {
		t.Fatal(status)
	}
	p.send(`{"type":"hello","v":1}`)
	if m := p.next(); m.Type != "welcome" || m.Device != "alice-phone" {
		t.Fatalf("%+v", m)
	}
	return p
}

func eventually(t *testing.T, ok func() bool) {
	for i := 0; i < 200; i++ {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestRejectsBadTokenAndVersion(t *testing.T) {
	_, _, addr, token := setup(t)
	if _, status := dial(t, addr, "wrong"); !strings.HasPrefix(status, "401") {
		t.Fatal(status)
	}
	p, _ := dial(t, addr, token)
	p.send(`{"type":"hello","v":2}`)
	if m := p.next(); m.Type != "error" {
		t.Fatalf("%+v", m)
	}
}

func TestOfflineCommandsRedeliveredUntilAckedAndPersisted(t *testing.T) {
	h, dir, addr, token := setup(t)
	a, _ := h.store.Enqueue("alice-phone", "pause", nil)
	b, _ := h.store.Enqueue("alice-phone", "resume", nil)

	p := connect(t, addr, token)
	if x, y := p.next(), p.next(); x.ID != a.ID || y.ID != b.ID {
		t.Fatal("order", x, y)
	}
	p.send(`{"type":"ack","id":"` + a.ID + `","ok":true}`)
	eventually(t, func() bool { return len(h.views()[0].Pending) == 1 })
	p.c.Close()

	reopened, err := OpenStore(dir) // as after a hub restart
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := reopened.Pending("alice-phone"); len(got) != 1 || got[0].ID != b.ID {
		t.Fatalf("%+v", got)
	}
	p = connect(t, addr, token)
	if m := p.next(); m.ID != b.ID {
		t.Fatalf("%+v", m)
	}
	p.send(`{"type":"ack","id":"` + b.ID + `","error":"nope"}`)
	p.send(`{"type":"ack","id":"` + b.ID + `","ok":true}`) // repeat is ignored
	p.send(`{"type":"status","activity":"idle"}`)
	eventually(t, func() bool { return h.views()[0].Status != nil })
	v := h.views()[0]
	if !v.Connected || len(v.Pending) != 0 || len(v.History) != 2 || v.History[1].State != "failed" {
		t.Fatalf("%+v", v)
	}
}

func TestLivePushNewestConnectionWinsAndRevoke(t *testing.T) {
	h, _, addr, token := setup(t)
	admin := httptest.NewServer(h.AdminHandler())
	defer admin.Close()
	old := connect(t, addr, token)
	p := connect(t, addr, token)
	if _, err := old.r.ReadByte(); err == nil {
		t.Fatal("old connection still open")
	}
	res, err := http.Post(admin.URL+"/devices/alice-phone/commands", "application/json", strings.NewReader(`{"cmd":"status"}`))
	if err != nil || res.StatusCode != 200 {
		t.Fatal(err, res)
	}
	if m := p.next(); m.Cmd != "status" {
		t.Fatalf("%+v", m)
	}
	req, _ := http.NewRequest("DELETE", admin.URL+"/devices/alice-phone", nil)
	if _, err := http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	if _, err := p.r.ReadByte(); err == nil {
		t.Fatal("revoked device still connected")
	}
	if _, status := dial(t, addr, token); !strings.HasPrefix(status, "401") {
		t.Fatal(status)
	}
}

func TestExpiryAndUnknownCommand(t *testing.T) {
	h, _, _, _ := setup(t)
	if _, err := h.store.Enqueue("alice-phone", "delete_everything", nil); err == nil {
		t.Fatal("accepted")
	}
	h.store.Enqueue("alice-phone", "pause", nil)
	h.store.now = func() time.Time { return time.Now().Add(commandTTL + time.Minute) }
	v := h.views()[0]
	if len(v.Pending) != 0 || v.History[0].State != "expired" {
		t.Fatalf("%+v", v)
	}
}

func TestDeviceHandlerHasNoAdminRoutes(t *testing.T) {
	h, _, _, _ := setup(t)
	w := httptest.NewRecorder()
	h.DeviceHandler().ServeHTTP(w, httptest.NewRequest("GET", "/devices", nil))
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
}
