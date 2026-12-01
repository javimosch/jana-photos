package gallery

// The gallery's part in permanent removal. It erases nothing. The media-backup
// hub, which keeps the record of what is being deleted, asks it to
//
//	hold      check that items are in Trash and that no folder group keeps their
//	          content, lock them against Restore, and say where the gallery lists them
//	release   unlock them again (only before anything was erased), and with
//	          "restore" take them out of Trash too
//	finished  forget the Trash entry of a content the inventory no longer lists
//
// These are on the app socket for the hub's own use: the hub does not pass them on
// for phones.

import (
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"time"
)

const holdSchema = `CREATE TABLE IF NOT EXISTS held (sha256 TEXT PRIMARY KEY, by_account TEXT NOT NULL, at INTEGER NOT NULL);`

const holdAtOnce = 20

var (
	errNotInTrash = errors.New("not in Trash")
	errKeptByElse = errors.New("another folder still keeps it")
	errHeld       = errors.New("it is being deleted")
)

func (e *EditsDB) Held() (map[string]bool, error) {
	rows, err := e.conn.Query("SELECT sha256 FROM held")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out[s] = true
	}
	return out, rows.Err()
}

type HeldContent struct {
	SHA   string   `json:"sha"`
	Size  int64    `json:"size"`
	Name  string   `json:"name"`
	Video bool     `json:"video"`
	Paths []string `json:"paths"` // every gallery entry of the content
}

// Hold locks the contents, all of them or none. Asking again for held ones is fine.
func (g *GalleryHandler) Hold(shas []string, by string) ([]HeldContent, error) {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	items, err := g.edits.Trashed()
	if err != nil {
		return nil, err
	}
	in := map[TrashKey]bool{}
	first := map[string]TrashItem{}
	for _, t := range items {
		in[t.TrashKey] = true
		first[t.SHA] = t
	}
	found, err := g.db.entries(shas)
	if err != nil {
		return nil, err
	}
	var out []HeldContent
	for _, sha := range shas {
		t, ok := first[sha]
		if !ok || len(found[sha]) == 0 {
			return nil, errNotInTrash
		}
		c := HeldContent{SHA: sha, Size: t.Size, Name: t.Name, Video: t.Video}
		for _, e := range found[sha] {
			if !in[TrashKey{sha, e.Place}] {
				return nil, errKeptByElse
			}
			if e.Size != t.Size {
				return nil, errNotInTrash // not the inventory that was trashed: look first
			}
			c.Paths = append(c.Paths, e.RelPath)
		}
		sort.Strings(c.Paths)
		out = append(out, c)
	}
	tx, err := g.edits.conn.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, sha := range shas {
		if _, err := tx.Exec("INSERT OR IGNORE INTO held VALUES (?,?,?)", sha, by, time.Now().Unix()); err != nil {
			return nil, err
		}
	}
	return out, tx.Commit()
}

func (g *GalleryHandler) Release(shas []string) error {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	for _, sha := range shas {
		if _, err := g.edits.conn.Exec("DELETE FROM held WHERE sha256 = ?", sha); err != nil {
			return err
		}
	}
	return nil
}

// restoreAll takes every Trash entry of these contents out of Trash.
func (g *GalleryHandler) restoreAll(shas []string, by string) error {
	items, err := g.edits.Trashed()
	if err != nil {
		return err
	}
	asked := map[string]bool{}
	for _, s := range shas {
		asked[s] = true
	}
	var keys []TrashKey
	for _, t := range items {
		if asked[t.SHA] {
			keys = append(keys, t.TrashKey)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	_, err = g.Restore(keys, by)
	return err
}

// Finished drops the Trash entries of held contents that the inventory no longer
// lists anywhere, and returns those. While any entry remains (say on a disk that
// is not connected) it stays in Trash, hidden and locked.
func (g *GalleryHandler) Finished(shas []string, by string) ([]string, error) {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	held, err := g.edits.Held()
	if err != nil {
		return nil, err
	}
	found, err := g.db.entries(shas)
	if err != nil {
		return nil, err
	}
	gone := []string{}
	for _, sha := range shas {
		if !held[sha] || len(found[sha]) > 0 {
			continue
		}
		tx, err := g.edits.conn.Begin()
		if err != nil {
			return nil, err
		}
		defer tx.Rollback()
		for _, q := range []string{
			"INSERT INTO trash_log (sha256, place, action, by_account, at) SELECT sha256, place, 'erased', ?2, ?3 FROM trash WHERE sha256 = ?1",
			"DELETE FROM trash WHERE sha256 = ?1", "DELETE FROM held WHERE sha256 = ?1"} {
			if _, err := tx.Exec(q, sha, by, time.Now().Unix()); err != nil {
				return nil, err
			}
		}
		if err := tx.Commit(); err != nil {
			return nil, err
		}
		gone = append(gone, sha)
	}
	return gone, g.refreshTrash()
}

// appPurge: POST {"shas":[...]} to /app/hold, /app/release or /app/finished.
func (g *GalleryHandler) appPurge(w http.ResponseWriter, r *http.Request, action, account string) {
	var in struct {
		SHAs    []string `json:"shas"`
		Restore bool     `json:"restore"`
	}
	most := holdAtOnce
	if action != "hold" {
		most = trashShown
	}
	if r.Header.Get("Content-Type") != "application/json" ||
		json.NewDecoder(http.MaxBytesReader(w, r.Body, 128<<10)).Decode(&in) != nil || len(in.SHAs) == 0 || len(in.SHAs) > most {
		sendError(w, "bad request", 400)
		return
	}
	seen := map[string]bool{}
	for _, s := range in.SHAs {
		if !shaPattern.MatchString(s) || seen[s] {
			sendError(w, "bad content", 400)
			return
		}
		seen[s] = true
	}
	var out any
	var err error
	switch action {
	case "hold":
		var held []HeldContent
		held, err = g.Hold(in.SHAs, account)
		out = map[string]any{"items": held}
	case "release":
		err = g.Release(in.SHAs)
		if err == nil && in.Restore {
			err = g.restoreAll(in.SHAs, account)
		}
		out = map[string]bool{"ok": true}
	case "finished":
		var gone []string
		gone, err = g.Finished(in.SHAs, account)
		out = map[string]any{"gone": gone}
	}
	switch {
	case errors.Is(err, errNotInTrash), errors.Is(err, errKeptByElse):
		sendError(w, err.Error(), 409)
	case err != nil:
		sendError(w, "Trash could not be changed", 500)
	default:
		sendJSON(w, out)
	}
}
