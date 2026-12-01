package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	commandTTL = 24 * time.Hour // a stale pause must not apply days later
	maxPending = 50
	maxHistory = 50
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// allowedCommands is everything the hub can ask a phone to do.
var allowedCommands = map[string]bool{"status": true, "pause": true, "resume": true, "set_folders": true,
	"list_dirs": true, "scan": true, "set_uploads": true}

var (
	errNoDevice = errors.New("no such device")
	errExists   = errors.New("device already exists")
	errFull     = errors.New("too many pending commands")
)

type Command struct {
	ID      string          `json:"id"`
	Cmd     string          `json:"cmd"`
	Args    json.RawMessage `json:"args,omitempty"`
	Created time.Time       `json:"created"`
}

type Result struct {
	Command
	State    string          `json:"state"` // "done" | "failed" | "expired"
	Error    string          `json:"error,omitempty"`
	Data     json.RawMessage `json:"data,omitempty"`
	Finished time.Time       `json:"finished"`
}

type Device struct {
	TokenHash string          `json:"tokenHash"`
	LastSeen  time.Time       `json:"lastSeen"`
	Hello     json.RawMessage `json:"hello,omitempty"`
	Status    json.RawMessage `json:"status,omitempty"`
	Pending   []Command       `json:"pending"`
	History   []Result        `json:"history"`
}

// Store keeps devices and their command queues in one JSON file.
type Store struct {
	mu      sync.Mutex
	path    string
	devices map[string]*Device
	now     func() time.Time
}

func OpenStore(dir string) (*Store, error) {
	s := &Store{path: filepath.Join(dir, "state.json"), devices: map[string]*Device{}, now: time.Now}
	b, err := os.ReadFile(s.path)
	if errors.Is(err, os.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	return s, json.Unmarshal(b, &s.devices)
}

// save writes atomically. Callers hold s.mu.
func (s *Store) save() error {
	b, err := json.MarshalIndent(s.devices, "", " ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(s.path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), s.path)
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// AddDevice returns the new token. Only its hash is kept.
func (s *Store) AddDevice(name string) (string, error) {
	if !nameRe.MatchString(name) {
		return "", errors.New("bad device name (a-z, 0-9, -)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devices[name] != nil {
		return "", errExists
	}
	token := randomHex(32)
	s.devices[name] = &Device{TokenHash: hashToken(token)}
	return token, s.save()
}

func (s *Store) RemoveDevice(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.devices[name] == nil {
		return errNoDevice
	}
	delete(s.devices, name)
	return s.save()
}

// Authenticate returns the device owning this token.
func (s *Store) Authenticate(token string) (string, bool) {
	h := []byte(hashToken(token))
	s.mu.Lock()
	defer s.mu.Unlock()
	for name, d := range s.devices {
		if subtle.ConstantTimeCompare(h, []byte(d.TokenHash)) == 1 {
			return name, true
		}
	}
	return "", false
}

// update runs fn on a device and saves.
func (s *Store) update(name string, fn func(*Device) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.devices[name]
	if d == nil {
		return errNoDevice
	}
	s.expire(d)
	if err := fn(d); err != nil {
		return err
	}
	return s.save()
}

func finish(d *Device, r Result) {
	d.History = append(d.History, r)
	if len(d.History) > maxHistory {
		d.History = d.History[len(d.History)-maxHistory:]
	}
}

func (s *Store) expire(d *Device) {
	keep := d.Pending[:0]
	for _, c := range d.Pending {
		if s.now().Sub(c.Created) > commandTTL {
			finish(d, Result{Command: c, State: "expired", Finished: s.now()})
		} else {
			keep = append(keep, c)
		}
	}
	d.Pending = keep
}

func (s *Store) Enqueue(name, cmd string, args json.RawMessage) (Command, error) {
	if !allowedCommands[cmd] {
		return Command{}, errors.New("unknown command: " + cmd)
	}
	c := Command{ID: randomHex(8), Cmd: cmd, Args: args, Created: s.now()}
	return c, s.update(name, func(d *Device) error {
		if len(d.Pending) >= maxPending {
			return errFull
		}
		d.Pending = append(d.Pending, c)
		return nil
	})
}

func (s *Store) Pending(name string) (out []Command, err error) {
	err = s.update(name, func(d *Device) error {
		out = append(out, d.Pending...)
		return nil
	})
	return
}

// Ack closes a pending command. Repeated or unknown IDs are ignored.
func (s *Store) Ack(name, id string, ok bool, msg string, data json.RawMessage) error {
	return s.update(name, func(d *Device) error {
		for i, c := range d.Pending {
			if c.ID != id {
				continue
			}
			state := "done"
			if !ok {
				state = "failed"
			}
			d.Pending = append(d.Pending[:i], d.Pending[i+1:]...)
			finish(d, Result{Command: c, State: state, Error: msg, Data: data, Finished: s.now()})
			// keep only the latest results' data: listings can be large
			if n := len(d.History) - 6; n >= 0 {
				d.History[n].Data = nil
			}
			break
		}
		return nil
	})
}

type DeviceView struct {
	Name      string          `json:"name"`
	Connected bool            `json:"connected"`
	LastSeen  time.Time       `json:"lastSeen"`
	Hello     json.RawMessage `json:"hello,omitempty"`
	Status    json.RawMessage `json:"status,omitempty"`
	Pending   []Command       `json:"pending"`
	History   []Result        `json:"history"`
}

func (s *Store) Views() []DeviceView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []DeviceView{}
	for name, d := range s.devices {
		s.expire(d)
		out = append(out, DeviceView{Name: name, LastSeen: d.LastSeen, Hello: d.Hello, Status: d.Status,
			Pending: append([]Command{}, d.Pending...), History: append([]Result{}, d.History...)})
	}
	return out
}
