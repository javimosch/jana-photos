package gallery

// Trash hides media from every listing, here and in the phone app. It erases
// nothing: no file and no inventory row is touched. What is in Trash lives in the
// edits database (-edits-db) with a log of who moved what, and when.
//
// An item is a content in a folder group (the "place"): all its copies in that
// group are hidden, so a duplicate does not keep junk on screen, while a copy in
// another person's folders stays.

import (
	"errors"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const trashAtOnce = 200

// trashedPaths holds the relpaths hidden because they are in Trash.
var trashedPaths atomic.Pointer[map[string]bool]

type TrashKey struct {
	SHA   string `json:"sha"`
	Place string `json:"place"`
}

type TrashItem struct {
	TrashKey
	Size  int64  `json:"size"`
	Name  string `json:"name"`
	Video bool   `json:"video"`
	Month string `json:"month"`
	Date  string `json:"date"`
	Owner string `json:"owner"`
	By    string `json:"by"`
	At    int64  `json:"at"`
}

const trashSchema = `
CREATE TABLE IF NOT EXISTS trash (sha256 TEXT NOT NULL, place TEXT NOT NULL, size INTEGER NOT NULL,
	name TEXT NOT NULL, video INTEGER NOT NULL, month TEXT NOT NULL, date TEXT NOT NULL, owner TEXT NOT NULL,
	by_account TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (sha256, place));
CREATE TABLE IF NOT EXISTS trash_log (id INTEGER PRIMARY KEY AUTOINCREMENT, sha256 TEXT NOT NULL,
	place TEXT NOT NULL, action TEXT NOT NULL, by_account TEXT NOT NULL, at INTEGER NOT NULL);`

// Trashed lists what is in Trash, the latest first.
func (e *EditsDB) Trashed() ([]TrashItem, error) {
	rows, err := e.conn.Query(`SELECT sha256, place, size, name, video, month, date, owner, by_account, at
		FROM trash ORDER BY at DESC, sha256, place`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TrashItem{}
	for rows.Next() {
		var t TrashItem
		if err := rows.Scan(&t.SHA, &t.Place, &t.Size, &t.Name, &t.Video, &t.Month, &t.Date, &t.Owner, &t.By, &t.At); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// change adds or removes items, all or none, and logs each one that changed.
func (e *EditsDB) change(add []TrashItem, restore []TrashKey, by string) (int, error) {
	tx, err := e.conn.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now, changed := time.Now().Unix(), 0
	note := func(k TrashKey, action string) error {
		changed++
		_, err := tx.Exec("INSERT INTO trash_log (sha256, place, action, by_account, at) VALUES (?,?,?,?,?)", k.SHA, k.Place, action, by, now)
		return err
	}
	for _, t := range add {
		res, err := tx.Exec("INSERT OR IGNORE INTO trash VALUES (?,?,?,?,?,?,?,?,?,?)",
			t.SHA, t.Place, t.Size, t.Name, t.Video, t.Month, t.Date, t.Owner, by, now)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			if err := note(t.TrashKey, "trash"); err != nil {
				return 0, err
			}
		}
	}
	for _, k := range restore {
		res, err := tx.Exec("DELETE FROM trash WHERE sha256 = ? AND place = ?", k.SHA, k.Place)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			if err := note(k, "restore"); err != nil {
				return 0, err
			}
		}
	}
	return changed, tx.Commit()
}

type entry struct {
	FileRecord
	Place, Model string
}

// entries returns every inventory entry of the given contents, trashed or not.
func (d *DB) entries(shas []string) (map[string][]entry, error) {
	out := map[string][]entry{}
	model, join := "''", ""
	if d.hasDevices {
		model, join = "COALESCE(m.model, '')", " LEFT JOIN media_info m ON m.sha256 = i.sha256"
	}
	for start := 0; start < len(shas); start += 500 {
		some := shas[start:min(start+500, len(shas))]
		args := make([]interface{}, len(some))
		for i, s := range some {
			args[i] = s
		}
		rows, err := d.conn.Query("SELECT i.relpath, i.size, i.sha256, i.taken, i.month, folder_group(i.vpath), "+model+
			" FROM (SELECT * FROM "+d.items+" WHERE sha256 IN (?"+strings.Repeat(",?", len(some)-1)+")) AS i"+join+
			" ORDER BY i.relpath", args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var e entry
			if err := rows.Scan(&e.RelPath, &e.Size, &e.SHA256, &e.Date, &e.Month, &e.Place, &e.Model); err != nil {
				rows.Close()
				return nil, err
			}
			out[e.SHA256] = append(out[e.SHA256], e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

type trashState struct {
	mu sync.Mutex // one change or refresh at a time
}

func shasOf(items []TrashItem) []string {
	seen := map[string]bool{}
	for _, t := range items {
		seen[t.SHA] = true
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// RefreshTrash recomputes what Trash hides. On failure the earlier set stays.
func (g *GalleryHandler) RefreshTrash() error {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	return g.refreshTrash()
}

func (g *GalleryHandler) refreshTrash() error {
	if g.edits == nil {
		trashedPaths.Store(nil)
		return nil
	}
	items, err := g.edits.Trashed()
	if err != nil {
		return err
	}
	in := map[TrashKey]bool{}
	for _, t := range items {
		in[t.TrashKey] = true
	}
	found, err := g.db.entries(shasOf(items))
	if err != nil {
		return err
	}
	hidden := map[string]bool{}
	for sha, list := range found {
		for _, e := range list {
			if in[TrashKey{sha, e.Place}] {
				hidden[e.RelPath] = true
			}
		}
	}
	trashedPaths.Store(&hidden)
	return nil
}

// KeepTrashApplied hides copies that the inventory gains later.
func (g *GalleryHandler) KeepTrashApplied(every time.Duration) {
	go func() {
		for range time.Tick(every) {
			if err := g.RefreshTrash(); err != nil {
				log.Printf("trash: %v", err)
			}
		}
	}()
}

var errNotListed = errors.New("not in the gallery")

// MoveToTrash trashes photos and videos the gallery lists, all or none.
func (g *GalleryHandler) MoveToTrash(keys []TrashKey, by string, modelOwners map[string]string) (int, error) {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	shas := make([]string, len(keys))
	for i, k := range keys {
		shas[i] = k.SHA
	}
	found, err := g.db.entries(shas)
	if err != nil {
		return 0, err
	}
	var add []TrashItem
next:
	for _, k := range keys {
		for _, e := range found[k.SHA] {
			video := hasExt(e.RelPath, videoExts)
			if e.Place == k.Place && (video || hasExt(e.RelPath, photoExts)) {
				add = append(add, TrashItem{TrashKey: k, Size: e.Size, Name: baseName(e.RelPath), Video: video,
					Month: e.Month, Date: e.Date, Owner: ownerName(e.Place, e.Model, modelOwners)})
				continue next
			}
		}
		return 0, errNotListed
	}
	n, err := g.edits.change(add, nil, by)
	if err != nil {
		return 0, err
	}
	return n, g.refreshTrash()
}

// Restore takes items out of Trash. It needs no inventory entry: whatever is in
// Trash can always be taken out.
func (g *GalleryHandler) Restore(keys []TrashKey, by string) (int, error) {
	g.trash.mu.Lock()
	defer g.trash.mu.Unlock()
	held, err := g.edits.Held()
	if err != nil {
		return 0, err
	}
	for _, k := range keys {
		if held[k.SHA] {
			return 0, errHeld // all or none
		}
	}
	n, err := g.edits.change(nil, keys, by)
	if err != nil {
		return 0, err
	}
	return n, g.refreshTrash()
}

// TrashSize is about what erasing would free on one copy of the library: each
// content once, and only if no entry of it stays outside Trash. kept counts the
// contents left out for that reason.
func (g *GalleryHandler) TrashSize(items []TrashItem) (bytes int64, kept int, err error) {
	in := map[TrashKey]bool{}
	size := map[string]int64{}
	for _, t := range items {
		in[t.TrashKey] = true
		size[t.SHA] = t.Size
	}
	found, err := g.db.entries(shasOf(items))
	if err != nil {
		return 0, 0, err
	}
next:
	for sha, n := range size {
		for _, e := range found[sha] {
			if !in[TrashKey{sha, e.Place}] {
				kept++
				continue next
			}
		}
		bytes += n
	}
	return bytes, kept, nil
}
