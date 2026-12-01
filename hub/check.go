package hub

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
)

const (
	maxCheckFiles = 500
	checkEvery    = 200 * time.Millisecond // per device, with a burst
	checkBurst    = 60
)

var shaRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

type bucket struct {
	tokens float64
	at     time.Time
}

// allow is a per-device rate limit for authenticated requests.
func (h *Hub) allow(name string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	b := h.buckets[name]
	if b == nil {
		b = &bucket{tokens: checkBurst, at: now}
		h.buckets[name] = b
	}
	b.tokens = min(checkBurst, b.tokens+float64(now.Sub(b.at))/float64(checkEvery))
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// serveCheck: POST {"files":[{sha256,size}]} -> {"states":["verified",...]},
// in the same order. No paths or names are ever returned.
func (h *Hub) serveCheck(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !h.allow(name) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	if h.checker == nil {
		http.Error(w, "hub has no inventory", http.StatusServiceUnavailable)
		return
	}
	var in struct {
		Files []content `json:"files"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 100<<10)).Decode(&in); err != nil || len(in.Files) == 0 || len(in.Files) > maxCheckFiles {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	states := make([]string, len(in.Files))
	for i, f := range in.Files {
		if !shaRe.MatchString(f.SHA256) || f.Size <= 0 {
			http.Error(w, "bad file", http.StatusBadRequest)
			return
		}
		s, err := h.checker.State(r.Context(), f)
		if err == nil && h.uploader != nil && (s == stateUnknown || s == stateBroken) {
			// an unusable inbox only means "not waiting": the gallery's answer stands
			if waiting, perr := h.uploader.pending(r.Context(), f); waiting {
				s = statePending
			} else if perr != nil && !errors.Is(perr, errUnavailable) {
				err = perr
			}
		}
		if err != nil {
			log.Printf("%s: check: %v", name, err)
			msg := "inventory unavailable"
			if errors.Is(err, errUnavailable) {
				msg = "server storage unavailable"
			}
			http.Error(w, msg, http.StatusServiceUnavailable)
			return
		}
		if h.purge != nil {
			// the record outranks whatever any disk still holds
			gone, err := h.purge.Blocked(r.Context(), f.SHA256)
			if err != nil {
				log.Printf("%s: check: %v", name, err)
				http.Error(w, "inventory unavailable", http.StatusServiceUnavailable)
				return
			}
			if gone {
				s = stateRemoved
			}
		}
		states[i] = s
	}
	w.Header().Set("Content-Type", "application/json")
	if h.seen != nil {
		var held []content
		for i, f := range in.Files {
			if states[i] == stateVerified || states[i] == stateIndexed {
				held = append(held, f)
			}
		}
		if err := h.seen.Record(r.Context(), name, held); err != nil {
			log.Printf("%s: could not record what it holds: %v", name, err) // the answer matters more
		}
	}
	out := map[string]any{"states": states, "galleryDisk": galleryDisk}
	if len(h.replicas) > 0 {
		there := make([]replicaState, len(h.replicas))
		for i, r := range h.replicas {
			there[i] = r.lookup(in.Files)
		}
		out["replicas"] = there
	}
	json.NewEncoder(w).Encode(out)
}
