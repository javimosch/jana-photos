package gallery

// The phone app's view of the gallery, served only on a Unix socket to the
// media-backup hub (-app-socket). The hub has authenticated the phone and names
// its account in X-Account; this side checks that the account exists. It lists
// and serves photos and videos. The one thing it can change is Trash (trash.go),
// which hides and restores and never touches a file or the inventory. Any account
// may trash or restore any photo or video. The web gallery's routes are not
// reachable here, and other kinds of file are never served.

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/user"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	appPageMax    = 120
	appThumbsOnce = 4 // thumbnails being made or read at the same time
)

type appItem struct {
	SHA   string `json:"sha"`
	Size  int64  `json:"size"`
	Month string `json:"month"`
	Date  string `json:"date"`
	Name  string `json:"name"`
	Video bool   `json:"video"`
	Owner string `json:"owner"` // who it is listed under, see owners.go
	Place string `json:"place"` // its folder group: what Trash is keyed by, with sha
}

type appPage struct {
	Items []appItem `json:"items"`
	Next  string    `json:"next"`
	Total int       `json:"total"`
	Mine  string    `json:"mine"`  // what this account's own are listed under; "" if it has none
	Trash int       `json:"trash"` // items in Trash; -1 if Trash is not available
}

func hasExt(name string, exts []string) bool {
	e := strings.TrimPrefix(strings.ToLower(path.Ext(name)), ".")
	for _, x := range exts {
		if e == x {
			return true
		}
	}
	return false
}

// ownGroup is the folder group named like the account (-groups "BOB=bob-*;ALICE=*").
func ownGroup(account string) string {
	for _, r := range groupRules {
		if strings.EqualFold(r.name, account) {
			return r.name
		}
	}
	return ""
}

func (g *GalleryHandler) appList(w http.ResponseWriter, r *http.Request, account string, modelOwners map[string]string) {
	q := r.URL.Query()
	mine := mineOf(account, modelOwners)
	own := mine.Group
	if own == "" && mine.any(g.db.hasDevices) {
		own = strings.ToUpper(account)
	}
	filter := MediaFilter{MediaOnly: true}
	switch q.Get("scope") {
	case "family":
	case "mine":
		if own == "" {
			sendError(w, "this account has no folders of its own", 404)
			return
		}
		filter.Mine = &mine
	default:
		sendError(w, "scope is mine or family", 400)
		return
	}
	switch q.Get("kind") {
	case "all":
	case "photos":
		filter.HideVideos = true
	case "videos":
		filter.HidePhotos = true
	default:
		sendError(w, "kind is all, photos or videos", 400)
		return
	}
	switch q.Get("sort") {
	case "newest":
	case "largest":
		filter.BySize = true
	default:
		sendError(w, "sort is newest or largest", 400)
		return
	}
	cursor, err := base64.RawURLEncoding.DecodeString(q.Get("cursor"))
	if err != nil {
		sendError(w, "bad cursor", 400)
		return
	}
	limit, _ := strconv.Atoi(q.Get("limit"))
	if limit <= 0 || limit > appPageMax {
		limit = appPageMax
	}
	found, err := g.db.Browse("", "", string(cursor), limit, false, false, nil, filter)
	if err != nil {
		sendError(w, "the list could not be read", 500)
		return
	}
	page := appPage{Items: []appItem{}, Total: found.Total, Mine: own, Trash: -1,
		Next: base64.RawURLEncoding.EncodeToString([]byte(found.NextCursor))}
	if g.edits != nil {
		trashed, err := g.edits.Trashed()
		if err != nil {
			sendError(w, "Trash could not be read", 500)
			return
		}
		page.Trash = len(trashed)
	}
	shas := make([]string, len(found.Files))
	for i, f := range found.Files {
		shas[i] = f.SHA256
	}
	all, err := g.db.entries(shas)
	if err != nil {
		sendError(w, "the list could not be read", 500)
		return
	}
	for _, f := range found.Files {
		it := appItem{SHA: f.SHA256, Size: f.Size, Month: f.Month, Date: f.Date, Name: baseName(f.RelPath), Video: hasExt(f.RelPath, videoExts)}
		for _, e := range all[f.SHA256] {
			if e.RelPath == f.RelPath {
				it.Place, it.Owner = e.Place, ownerName(e.Place, e.Model, modelOwners)
			}
		}
		page.Items = append(page.Items, it)
	}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, page)
}

func baseName(relpath string) string { return path.Base(relpath) }

type appTrash struct {
	Items []TrashItem `json:"items"` // at most trashShown, the latest first
	Total int         `json:"total"`
	Bytes int64       `json:"bytes"` // see TrashSize
	Kept  int         `json:"kept"`
}

const trashShown = 1000

func (g *GalleryHandler) appTrashList(w http.ResponseWriter) {
	items, err := g.edits.Trashed()
	if err != nil {
		sendError(w, "Trash could not be read", 500)
		return
	}
	bytes, kept, err := g.TrashSize(items)
	if err != nil {
		sendError(w, "Trash could not be measured", 500)
		return
	}
	out := appTrash{Items: items[:min(len(items), trashShown)], Total: len(items), Bytes: bytes, Kept: kept}
	w.Header().Set("Cache-Control", "no-store")
	sendJSON(w, out)
}

// appChange: POST {"items":[{"sha":..., "place":...}]} to /app/trash or /app/restore.
func (g *GalleryHandler) appChange(w http.ResponseWriter, r *http.Request, restore bool, account string, modelOwners map[string]string) {
	if r.Header.Get("Content-Type") != "application/json" {
		sendError(w, "send JSON", 400)
		return
	}
	var in struct {
		Items []TrashKey `json:"items"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || len(in.Items) == 0 || len(in.Items) > trashAtOnce {
		sendError(w, "1 to 200 items are needed", 400)
		return
	}
	for _, k := range in.Items {
		if !shaPattern.MatchString(k.SHA) || len(k.Place) > 100 {
			sendError(w, "bad item", 400)
			return
		}
	}
	var n int
	var err error
	if restore {
		n, err = g.Restore(in.Items, account)
	} else {
		n, err = g.MoveToTrash(in.Items, account, modelOwners)
	}
	switch {
	case errors.Is(err, errHeld):
		sendError(w, "it is being deleted: it can't be restored", 409)
		return
	case errors.Is(err, errNotListed):
		sendError(w, "not in the gallery: nothing was moved", 400)
		return
	case err != nil:
		log.Printf("trash: %v", err)
		sendError(w, "Trash could not be changed", 500)
		return
	}
	log.Printf("trash: %s %s %d", account, map[bool]string{false: "moved to Trash", true: "restored"}[restore], n)
	sendJSON(w, map[string]int{"changed": n})
}

// AppHandler serves GET /app/list, /app/thumb/{sha} and /app/file/{sha}.
func (g *GalleryHandler) AppHandler(auth *Auth) http.Handler {
	thumbing := make(chan struct{}, appThumbsOnce)
	// media lets through only the content of a photo or video the gallery lists
	media := func(w http.ResponseWriter, r *http.Request) (string, bool) {
		sha := r.PathValue("sha")
		if len(sha) != 64 || strings.Trim(sha, "0123456789abcdef") != "" {
			sendError(w, "invalid sha256", 400)
			return "", false
		}
		f, err := g.db.GetBySHA(sha)
		if err != nil || !(hasExt(f.RelPath, photoExts) || hasExt(f.RelPath, videoExts)) {
			sendError(w, "not found", 404)
			return "", false
		}
		return sha, true
	}
	m := http.NewServeMux()
	m.HandleFunc("GET /app/list", func(w http.ResponseWriter, r *http.Request) {
		g.appList(w, r, r.Header.Get("X-Account"), auth.cameraOwners())
	})
	withTrash := func(f func(http.ResponseWriter, *http.Request)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if g.edits == nil {
				sendError(w, "Trash is not set up on this gallery", 404)
				return
			}
			f(w, r)
		}
	}
	m.HandleFunc("GET /app/trash", withTrash(func(w http.ResponseWriter, r *http.Request) { g.appTrashList(w) }))
	for _, action := range []string{"trash", "restore"} {
		m.HandleFunc("POST /app/"+action, withTrash(func(w http.ResponseWriter, r *http.Request) {
			g.appChange(w, r, action == "restore", r.Header.Get("X-Account"), auth.cameraOwners())
		}))
	}
	m.HandleFunc("GET /app/thumb/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha, ok := media(w, r)
		if !ok {
			return
		}
		select {
		case thumbing <- struct{}{}:
			defer func() { <-thumbing }()
		case <-r.Context().Done():
			return
		}
		as := r.Clone(r.Context())
		as.URL.Path = "/api/thumb/" + sha
		g.handleThumb(w, as)
	})
	m.HandleFunc("GET /app/file/{sha}", func(w http.ResponseWriter, r *http.Request) {
		sha, ok := media(w, r)
		if !ok {
			return
		}
		as := r.Clone(r.Context())
		as.URL.Path = "/api/download/" + sha
		g.handleDownload(w, as)
	})
	for _, action := range []string{"hold", "release", "finished"} {
		m.HandleFunc("POST /app/"+action, withTrash(func(w http.ResponseWriter, r *http.Request) {
			g.appPurge(w, r, action, r.Header.Get("X-Account"))
		}))
	}
	views := g.WithVisibility(m)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		account := r.Header.Get("X-Account")
		if !accountIDRe.MatchString(account) {
			sendError(w, "no account", 403)
			return
		}
		if hash, _ := auth.user(account); hash == "" {
			sendError(w, "this phone's account does not exist in the gallery", 403)
			return
		}
		views.ServeHTTP(w, r)
	})
}

// listenApp makes the socket usable by its owner and, if named, one group.
func listenApp(socket, group string) (net.Listener, error) {
	if info, err := os.Lstat(socket); err == nil {
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("%s exists and is not a socket", socket)
		}
		if err := os.Remove(socket); err != nil {
			return nil, err
		}
	}
	l, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	mode := os.FileMode(0600)
	if group != "" {
		gr, err := user.LookupGroup(group)
		if err != nil {
			l.Close()
			return nil, err
		}
		gid, _ := strconv.Atoi(gr.Gid)
		if err := os.Chown(socket, -1, gid); err != nil {
			l.Close()
			return nil, err
		}
		mode = 0660
	}
	if err := os.Chmod(socket, mode); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

func (g *GalleryHandler) serveApp(l net.Listener, auth *Auth) error {
	return (&http.Server{Handler: g.AppHandler(auth), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}).Serve(l)
}
