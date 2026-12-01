package hub

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const protocolVersion = 1

// message is every frame in both directions; "type" says which fields apply.
//
//	phone -> hub: hello, status, ack, error
//	hub -> phone: welcome, command, error
type message struct {
	Type   string          `json:"type"`
	V      int             `json:"v,omitempty"`
	Device string          `json:"device,omitempty"`
	ID     string          `json:"id,omitempty"`
	Cmd    string          `json:"cmd,omitempty"`
	Args   json.RawMessage `json:"args,omitempty"`
	OK     bool            `json:"ok,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"` // result of a command, in its ack
	Error  string          `json:"error,omitempty"`
}

type session struct {
	conn     net.Conn
	mu       sync.Mutex // serialises writes and guards sent
	sent     map[string]bool
	lastSeen time.Time // guarded by Hub.mu
}

func (s *session) write(op byte, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return writeFrame(s.conn, op, data)
}

func (s *session) send(m message) error {
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return s.write(opText, b)
}

type Hub struct {
	store                  *Store
	pingEvery, readTimeout time.Duration
	mu                     sync.Mutex
	sessions               map[string]*session
	buckets                map[string]*bucket
	checker                *Checker  // nil without -inventory
	uploader               *Uploader // nil unless uploads are enabled
	replicas               []*replicaReport
	enrol                  *Enrolment        // nil unless -enrol-socket is set
	seen                   *SeenFiles        // nil without -inventory
	liveChecks             map[string]string // disk name to its check command
	gallery                *http.Client      // nil unless -gallery-socket is set
	cloudUses              map[string]*cloudUse
	purge                  *Purger  // nil without -inventory
	checking               sync.Map // devices with a live check in flight
	uploading              sync.Map // devices with an upload request in flight
}

func NewHub(store *Store) *Hub {
	return &Hub{store: store, pingEvery: 30 * time.Second, readTimeout: 90 * time.Second, sessions: map[string]*session{}, buckets: map[string]*bucket{}}
}

func (h *Hub) session(name string) *session {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.sessions[name]
}

// flush sends, in order, the pending commands this connection has not had yet.
// Unacknowledged ones are sent again on the next connection.
func (h *Hub) flush(name string, s *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	pending, err := h.store.Pending(name)
	if err != nil {
		log.Printf("%s: pending: %v", name, err)
		return
	}
	for _, c := range pending {
		if s.sent[c.ID] {
			continue
		}
		b, err := json.Marshal(message{Type: "command", V: protocolVersion, ID: c.ID, Cmd: c.Cmd, Args: c.Args})
		if err == nil {
			err = writeFrame(s.conn, opText, b)
		}
		if err != nil {
			s.conn.Close()
			return
		}
		s.sent[c.ID] = true
	}
}

func (h *Hub) serveWS(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, reader, err := upgrade(w, r)
	if err != nil {
		return
	}
	defer conn.Close()
	s := &session{conn: conn, sent: map[string]bool{}}

	// The first message must be a hello in our protocol version.
	conn.SetReadDeadline(time.Now().Add(15 * time.Second))
	op, data, err := readFrame(reader)
	var hello message
	if err != nil || op != opText || json.Unmarshal(data, &hello) != nil || hello.Type != "hello" || hello.V != protocolVersion {
		s.send(message{Type: "error", V: protocolVersion, Error: "expected hello with v=1"})
		return
	}
	// The token may have been revoked since the upgrade.
	if err := h.store.update(name, func(d *Device) error { d.Hello, d.LastSeen = data, time.Now(); return nil }); err != nil {
		return
	}
	if s.send(message{Type: "welcome", V: protocolVersion, Device: name}) != nil {
		return
	}

	h.mu.Lock()
	old := h.sessions[name]
	s.lastSeen = time.Now()
	h.sessions[name] = s
	h.mu.Unlock()
	if old != nil {
		old.conn.Close()
	}
	log.Printf("%s: connected", name)

	done := make(chan struct{})
	defer func() {
		close(done)
		h.mu.Lock()
		if h.sessions[name] == s {
			delete(h.sessions, name)
		}
		seen := s.lastSeen
		h.mu.Unlock()
		h.store.update(name, func(d *Device) error {
			if seen.After(d.LastSeen) {
				d.LastSeen = seen
			}
			return nil
		})
		log.Printf("%s: disconnected", name)
	}()
	go func() {
		t := time.NewTicker(h.pingEvery)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				if s.write(opPing, nil) != nil {
					conn.Close()
					return
				}
			}
		}
	}()
	h.flush(name, s)

	for {
		conn.SetReadDeadline(time.Now().Add(h.readTimeout))
		op, data, err := readFrame(reader)
		if err != nil || op == opClose {
			return
		}
		h.mu.Lock()
		s.lastSeen = time.Now()
		h.mu.Unlock()
		switch op {
		case opPing:
			if s.write(opPong, data) != nil {
				return
			}
		case opText:
			if err := h.receive(name, data); err != nil {
				log.Printf("%s: %v", name, err)
				s.send(message{Type: "error", V: protocolVersion, Error: err.Error()})
			}
		}
	}
}

func (h *Hub) receive(name string, data []byte) error {
	var m message
	if err := json.Unmarshal(data, &m); err != nil {
		return errors.New("bad json")
	}
	switch m.Type {
	case "status":
		return h.store.update(name, func(d *Device) error { d.Status, d.LastSeen = data, time.Now(); return nil })
	case "ack":
		log.Printf("%s: ack %s ok=%v %s", name, m.ID, m.OK, m.Error)
		return h.store.Ack(name, m.ID, m.OK, m.Error, m.Data)
	case "error":
		log.Printf("%s: phone reported: %s", name, m.Error)
		return nil
	}
	return errors.New("unknown message type")
}

// DeviceHandler is the only thing exposed to phones.
func (h *Hub) DeviceHandler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("/ws", h.serveWS)
	m.HandleFunc("POST /v1/check", h.serveCheck)
	m.HandleFunc("POST /v1/enrol", h.serveEnrol)
	m.HandleFunc("POST /v1/item-check", h.serveItemCheck)
	m.HandleFunc("GET /v1/cloud/{what}", h.serveCloud)
	m.HandleFunc("POST /v1/cloud/{what}", h.serveCloud)
	m.HandleFunc("GET /v1/purge", h.servePurge)
	m.HandleFunc("POST /v1/purge", h.servePurge)
	m.HandleFunc("POST /v1/purge/{action}", h.servePurge)
	m.HandleFunc("GET /v1/cloud/{what}/{sha}", h.serveCloud)
	m.HandleFunc("GET /v1/upload", h.serveUpload)
	m.HandleFunc("PUT /v1/upload", h.serveUpload)
	return m
}

func (h *Hub) views() []DeviceView {
	views := h.store.Views()
	h.mu.Lock()
	for i := range views {
		if s := h.sessions[views[i].Name]; s != nil {
			views[i].Connected, views[i].LastSeen = true, s.lastSeen
		}
	}
	h.mu.Unlock()
	sort.Slice(views, func(i, j int) bool { return views[i].Name < views[j].Name })
	return views
}

// AdminHandler must only be served on the owner-only Unix socket.
func (h *Hub) AdminHandler() http.Handler {
	m := http.NewServeMux()
	reply := func(w http.ResponseWriter, v any, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			code := http.StatusBadRequest
			if errors.Is(err, errNoDevice) {
				code = http.StatusNotFound
			}
			w.WriteHeader(code)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
	m.HandleFunc("GET /removals", func(w http.ResponseWriter, r *http.Request) {
		if h.purge == nil {
			reply(w, nil, errors.New("this hub keeps no removals"))
			return
		}
		q, err := h.purge.Queue(r.Context())
		reply(w, q, err)
	})
	m.HandleFunc("POST /removals/{sha}/revert", func(w http.ResponseWriter, r *http.Request) {
		name, err := h.Revert(r.Context(), r.PathValue("sha"))
		reply(w, map[string]string{"reverted": name}, err)
	})
	m.HandleFunc("GET /wanted/{device}/{replica}", func(w http.ResponseWriter, r *http.Request) {
		days, err := strconv.Atoi(r.URL.Query().Get("days"))
		if err != nil || days < 1 || days > 365 {
			days = 7
		}
		out, err := h.wanted(r.Context(), r.PathValue("device"), r.PathValue("replica"), time.Now().AddDate(0, 0, -days))
		reply(w, out, err)
	})
	m.HandleFunc("GET /devices", func(w http.ResponseWriter, r *http.Request) { reply(w, h.views(), nil) })
	m.HandleFunc("POST /devices/{name}", func(w http.ResponseWriter, r *http.Request) {
		token, err := h.store.AddDevice(r.PathValue("name"))
		reply(w, map[string]string{"token": token}, err)
	})
	m.HandleFunc("DELETE /devices/{name}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("name")
		err := h.store.RemoveDevice(name)
		if s := h.session(name); err == nil && s != nil {
			s.conn.Close()
		}
		reply(w, map[string]bool{"ok": true}, err)
	})
	m.HandleFunc("POST /devices/{name}/commands", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Cmd  string          `json:"cmd"`
			Args json.RawMessage `json:"args"`
		}
		if err := json.NewDecoder(io.LimitReader(r.Body, 32<<10)).Decode(&in); err != nil {
			reply(w, nil, errors.New("bad json"))
			return
		}
		name := r.PathValue("name")
		c, err := h.store.Enqueue(name, in.Cmd, in.Args)
		s := h.session(name)
		if err == nil && s != nil {
			h.flush(name, s)
		}
		reply(w, map[string]any{"id": c.ID, "connected": s != nil}, err)
	})
	return m
}
