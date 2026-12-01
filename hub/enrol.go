package hub

// Connecting a new phone without copying a token by hand.
//
// The gallery, which knows who is signed in, asks for a one-time code for that
// account over its own Unix socket: it can do nothing else there. The phone makes
// its own token and sends only the token's hash together with the code, so no
// token ever travels from the server, and a lost reply can safely be retried.

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	codeLife         = 10 * time.Minute
	maxAccountPhones = 10
	enrolEvery       = time.Second // for everyone together: the hub only sees its proxy
	enrolBurst       = 10
)

var accountRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`) // no dash: it separates account from phone

var (
	errBadCode  = errors.New("this setup code is not valid: it may have expired or been used")
	errTooMany  = errors.New("this account already has the most phones allowed")
	errNoRecord = errors.New("no such code")
)

type enrolCode struct {
	id, account, codeHash string
	expires               time.Time
	device, tokenHash     string // set once used
}

type Enrolment struct {
	store *Store
	url   string // what phones connect to
	pin   string // certificate SHA-256
	now   func() time.Time

	mu     sync.Mutex
	codes  map[string]*enrolCode // one per account; kept in memory: a restart voids them
	tokens float64
	at     time.Time
}

// NewEnrolment checks the address phones will be told to use.
func NewEnrolment(store *Store, publicURL, pin string) (*Enrolment, error) {
	u, err := url.Parse(publicURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("-enrol-url must be https://host[:port]")
	}
	return &Enrolment{store: store, url: publicURL, pin: pin, now: time.Now, codes: map[string]*enrolCode{}}, nil
}

// Issue makes the only valid code of an account; any earlier one stops working.
func (e *Enrolment) Issue(account string) (id, link string, expires time.Time, err error) {
	if !accountRe.MatchString(account) {
		return "", "", time.Time{}, errors.New("bad account id")
	}
	if len(e.store.accountDevices(account)) >= maxAccountPhones {
		return "", "", time.Time{}, errTooMany
	}
	code := randomHex(16)
	c := &enrolCode{id: randomHex(8), account: account, codeHash: hashToken(code), expires: e.now().Add(codeLife)}
	e.mu.Lock()
	e.codes[account] = c
	e.mu.Unlock()
	q := url.Values{"v": {"1"}, "server": {e.url}, "pin": {e.pin}, "code": {code}}
	return c.id, "janabackups://setup?" + q.Encode(), c.expires, nil
}

// State of a code, for the account that asked for it: live, used or expired. A
// replaced code is unknown.
func (e *Enrolment) State(account, id string) (state, device string, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	c := e.codes[account]
	switch {
	case c == nil || c.id != id:
		return "", "", errNoRecord
	case c.device != "":
		return "used", c.device, nil
	case !e.now().Before(c.expires):
		return "expired", "", nil
	}
	return "live", "", nil
}

// Redeem registers the phone holding the token behind tokenHash.
func (e *Enrolment) Redeem(code, tokenHash string) (string, error) {
	if !shaRe.MatchString(tokenHash) {
		return "", errBadCode
	}
	want := []byte(hashToken(code))
	e.mu.Lock()
	defer e.mu.Unlock()
	var c *enrolCode
	for _, x := range e.codes {
		if subtle.ConstantTimeCompare(want, []byte(x.codeHash)) == 1 {
			c = x
		}
	}
	if c == nil || !e.now().Before(c.expires) {
		return "", errBadCode
	}
	if c.device != "" {
		// the same phone asking again (its reply was lost) is told the same thing
		if subtle.ConstantTimeCompare([]byte(tokenHash), []byte(c.tokenHash)) == 1 && e.store.has(c.device, tokenHash) {
			return c.device, nil
		}
		return "", errBadCode
	}
	device, err := e.store.addAccountDevice(c.account, tokenHash, maxAccountPhones)
	if err != nil {
		return "", err
	}
	c.device, c.tokenHash = device, tokenHash
	return device, nil
}

func (e *Enrolment) allow() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := e.now()
	if e.at.IsZero() {
		e.tokens, e.at = enrolBurst, now
	}
	e.tokens = min(enrolBurst, e.tokens+float64(now.Sub(e.at))/float64(enrolEvery))
	e.at = now
	if e.tokens < 1 {
		return false
	}
	e.tokens--
	return true
}

// serveEnrol is the one request a phone can make without a token:
// POST {"code":..., "tokenHash":...} -> {"device":...}
func (h *Hub) serveEnrol(w http.ResponseWriter, r *http.Request) {
	if h.enrol == nil {
		http.NotFound(w, r)
		return
	}
	if !h.enrol.allow() {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	var in struct{ Code, TokenHash string }
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in); err != nil || in.Code == "" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	device, err := h.enrol.Redeem(in.Code, in.TokenHash)
	switch {
	case errors.Is(err, errBadCode):
		http.Error(w, err.Error(), http.StatusForbidden)
	case errors.Is(err, errTooMany):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		log.Printf("enrol: %v", err)
		http.Error(w, "could not register the phone", http.StatusInternalServerError)
	default:
		log.Printf("%s: enrolled with a setup code", device)
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"device": device})
	}
}

type accountPhone struct {
	Name      string    `json:"name"`
	Connected bool      `json:"connected"`
	LastSeen  time.Time `json:"lastSeen"`
}

// EnrolHandler is all the gallery can do: make a code for an account, ask what
// became of it, and list an account's phones. No removal, no commands, no status.
func (h *Hub) EnrolHandler() http.Handler {
	m := http.NewServeMux()
	reply := func(w http.ResponseWriter, code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(v)
	}
	fail := func(w http.ResponseWriter, err error) {
		code := http.StatusBadRequest
		if errors.Is(err, errNoRecord) {
			code = http.StatusNotFound
		} else if errors.Is(err, errTooMany) {
			code = http.StatusConflict
		}
		reply(w, code, map[string]string{"error": err.Error()})
	}
	m.HandleFunc("POST /accounts/{account}/codes", func(w http.ResponseWriter, r *http.Request) {
		id, link, expires, err := h.enrol.Issue(r.PathValue("account"))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, map[string]any{"id": id, "link": link, "expiresAt": expires.Unix()})
	})
	m.HandleFunc("GET /accounts/{account}/codes/{id}", func(w http.ResponseWriter, r *http.Request) {
		state, device, err := h.enrol.State(r.PathValue("account"), r.PathValue("id"))
		if err != nil {
			fail(w, err)
			return
		}
		reply(w, 200, map[string]string{"state": state, "device": device})
	})
	m.HandleFunc("GET /accounts/{account}/phones", func(w http.ResponseWriter, r *http.Request) {
		account := r.PathValue("account")
		if !accountRe.MatchString(account) {
			fail(w, errors.New("bad account id"))
			return
		}
		out := []accountPhone{}
		for name, seen := range h.store.accountDevices(account) {
			out = append(out, accountPhone{name, h.session(name) != nil, seen})
		}
		sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
		reply(w, 200, out)
	})
	return m
}

// deviceAccount is the account a device name belongs to: the part before the dash.
func deviceAccount(name string) string {
	account, _, _ := strings.Cut(name, "-")
	return account
}

func (s *Store) accountDevices(account string) map[string]time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[string]time.Time{}
	for name, d := range s.devices {
		if deviceAccount(name) == account {
			out[name] = d.LastSeen
		}
	}
	return out
}

func (s *Store) has(name, tokenHash string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.devices[name]
	return d != nil && d.TokenHash == tokenHash
}

// addAccountDevice registers account-phone, account-phone-2, ... under one lock.
func (s *Store) addAccountDevice(account, tokenHash string, most int) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for name, d := range s.devices {
		if d.TokenHash == tokenHash {
			return "", errBadCode // one token must never name two devices
		}
		if deviceAccount(name) == account {
			n++
		}
	}
	if n >= most {
		return "", errTooMany
	}
	name := account + "-phone"
	for i := 2; s.devices[name] != nil; i++ {
		name = account + "-phone-" + strconv.Itoa(i)
	}
	s.devices[name] = &Device{TokenHash: tokenHash}
	if err := s.save(); err != nil {
		delete(s.devices, name)
		return "", err
	}
	return name, nil
}
