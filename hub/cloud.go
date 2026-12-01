package hub

// Browsing what is backed up, from the phone. The hub authenticates the phone and
// passes the question to the gallery over its view-only Unix socket
// (-gallery-socket), naming the account the phone belongs to. The phone cannot
// choose the account. Besides reading, the only requests are moving items to
// Trash and restoring them; the gallery erases nothing for either.

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	cloudBurst    = 300
	cloudEvery    = 25 * time.Millisecond // per phone: a screen of thumbnails at once, then a steady scroll
	cloudInFlight = 6
	cloudLongest  = 30 * time.Minute // one video part or photo
	cloudBody     = 64 << 10         // a list of items for Trash
)

type cloudUse struct {
	bucket
	flying int
}

// cloudEnter applies the limits of one phone; call the returned func when done.
func (h *Hub) cloudEnter(name string) (func(), bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cloudUses == nil {
		h.cloudUses = map[string]*cloudUse{}
	}
	now := time.Now()
	u := h.cloudUses[name]
	if u == nil {
		u = &cloudUse{bucket: bucket{tokens: cloudBurst, at: now}}
		h.cloudUses[name] = u
	}
	u.tokens = min(cloudBurst, u.tokens+float64(now.Sub(u.at))/float64(cloudEvery))
	u.at = now
	if u.tokens < 1 || u.flying >= cloudInFlight {
		return nil, false
	}
	u.tokens--
	u.flying++
	return func() { h.mu.Lock(); u.flying--; h.mu.Unlock() }, true
}

func galleryClient(socket string) *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{MaxIdleConns: 8, MaxIdleConnsPerHost: 8, IdleConnTimeout: 30 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second, DisableCompression: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			}}}
}

// serveCloud: GET /v1/cloud/list?scope&kind&sort&cursor&limit,
// GET /v1/cloud/thumb/{sha}, GET /v1/cloud/file/{sha} (with Range),
// GET /v1/cloud/trash, POST /v1/cloud/trash and /v1/cloud/restore (JSON).
func (h *Hub) serveCloud(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.gallery == nil {
		http.NotFound(w, r)
		return
	}
	what, sha := r.PathValue("what"), r.PathValue("sha")
	target := url.URL{Scheme: "http", Host: "gallery"}
	change := r.Method == http.MethodPost
	switch {
	case change && (what == "trash" || what == "restore") && sha == "":
		target.Path = "/app/" + what
	case change:
		http.NotFound(w, r)
		return
	case what == "trash" && sha == "":
		target.Path = "/app/trash"
	case what == "list" && sha == "":
		target.Path = "/app/list"
		in, out := r.URL.Query(), url.Values{}
		for _, k := range []string{"scope", "kind", "sort", "cursor", "limit"} {
			if v := in.Get(k); v != "" {
				out.Set(k, v)
			}
		}
		target.RawQuery = out.Encode()
	case (what == "thumb" || what == "file") && shaRe.MatchString(sha):
		target.Path = "/app/" + what + "/" + sha
	default:
		http.NotFound(w, r)
		return
	}
	done, free := h.cloudEnter(name)
	if !free {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	defer done()
	ctx, cancel := context.WithTimeout(r.Context(), cloudLongest)
	defer cancel()
	var body io.Reader
	if change {
		b, err := io.ReadAll(io.LimitReader(r.Body, cloudBody+1))
		if err != nil || len(b) > cloudBody || !json.Valid(b) {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		body = bytes.NewReader(b)
	}
	ask, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ask.Header.Set("X-Account", deviceAccount(name))
	if change {
		ask.Header.Set("Content-Type", "application/json")
	}
	if v := r.Header.Get("Range"); v != "" && what == "file" {
		ask.Header.Set("Range", v)
	}
	res, err := h.gallery.Do(ask)
	if err != nil {
		log.Printf("%s: gallery: %v", name, err)
		http.Error(w, "the gallery cannot be reached", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case 200, 206, 400, 403, 404, 409, 416:
	default:
		log.Printf("%s: gallery answered %d to %s", name, res.StatusCode, what)
		http.Error(w, "the gallery could not answer", http.StatusBadGateway)
		return
	}
	if change && res.StatusCode == 200 {
		log.Printf("%s: %s from the app", name, what) // the gallery keeps the log of which items
	}
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges"} {
		if v := res.Header.Get(k); v != "" {
			w.Header().Set(k, v)
		}
	}
	w.Header().Set("Cache-Control", "private, no-store")
	w.WriteHeader(res.StatusCode)
	io.Copy(w, res.Body) // a phone that goes away ends the copy
}
