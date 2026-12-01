package gallery

// The metadata part of index: media_info, media_dates and an empty devices table,
// which may hold readable labels for camera models.

import (
	"database/sql"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"
)

const metaSchema = `
CREATE TABLE IF NOT EXISTS media_info (sha256 TEXT PRIMARY KEY, make TEXT NOT NULL, model TEXT NOT NULL,
	status TEXT NOT NULL, scanned_at INTEGER);
CREATE INDEX IF NOT EXISTS idx_media_info_model ON media_info(model);
CREATE TABLE IF NOT EXISTS media_dates (sha256 TEXT PRIMARY KEY, taken TEXT NOT NULL, source TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS devices (model TEXT PRIMARY KEY, label TEXT NOT NULL, type TEXT NOT NULL);`

type metaReport struct {
	// preview: known contents not yet looked at; new files are not counted, as
	// their content is not read
	Pending int         `json:"pending"`
	Read    int         `json:"read"`
	NotRead []indexNote `json:"notRead"` // nothing recorded; a later run tries again
}

type metaDone struct{ info, dates bool }

// recorded returns which contents have which rows. The database may lack the tables.
func recorded(db *sql.DB) (map[string]metaDone, error) {
	out := map[string]metaDone{}
	for _, table := range []string{"media_info", "media_dates"} {
		var n int
		if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?", table).Scan(&n); err != nil {
			return nil, err
		}
		if n == 0 {
			continue
		}
		rows, err := db.Query("SELECT sha256 FROM " + table)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				rows.Close()
				return nil, err
			}
			d := out[sha]
			if table == "media_info" {
				d.info = true
			} else {
				d.dates = true
			}
			out[sha] = d
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return out, nil
}

// unrecorded groups, by content, the rows still to be looked at.
func unrecorded(rows map[string]storedRow, done map[string]metaDone) (shas []string, paths map[string][]string) {
	paths = map[string][]string{}
	for p, r := range rows {
		if d := done[r.sha]; r.sha != "" && !(d.info && d.dates) {
			paths[r.sha] = append(paths[r.sha], p)
		}
	}
	for sha, list := range paths {
		sort.Strings(list)
		shas = append(shas, sha)
	}
	sort.Slice(shas, func(i, j int) bool { return paths[shas[i]][0] < paths[shas[j]][0] })
	return shas, paths
}

// asIndexed returns the first path whose file is still what its row describes, so
// that nothing read from other content is recorded under this one.
func asIndexed(root string, paths []string, rows map[string]storedRow) (string, fs.FileInfo) {
	for _, p := range paths {
		if !filepath.IsLocal(p) {
			continue
		}
		full := filepath.Join(root, p)
		if st, err := os.Lstat(full); err == nil && st.Mode().IsRegular() &&
			st.Size() == rows[p].size && st.ModTime().Unix() == rows[p].mtime {
			return full, st
		}
	}
	return "", nil
}

type metaWrite struct {
	sha string
	m   mediaMeta
}

// writeMeta only adds: a row that is already there stays as it is.
func writeMeta(db *sql.DB, batch []metaWrite) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, w := range batch {
		if _, err := tx.Exec("INSERT OR IGNORE INTO media_info (sha256, make, model, status, scanned_at) VALUES (?,?,?,?,?)",
			w.sha, w.m.Make, w.m.Model, w.m.Status, now); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO media_dates (sha256, taken, source) VALUES (?,?,?)",
			w.sha, w.m.Taken, w.m.Source); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// recordMeta looks at every content that has no record yet. Contents whose file is
// not here are left for a run that finds it.
func recordMeta(db *sql.DB, root string, rep *indexReport) error {
	if _, err := db.Exec(metaSchema); err != nil {
		return err
	}
	rows, _, err := readInventory(db)
	if err != nil {
		return err
	}
	done, err := recorded(db)
	if err != nil {
		return err
	}
	shas, paths := unrecorded(rows, done)
	var batch []metaWrite
	flush := func() error {
		if err := writeMeta(db, batch); err != nil {
			return err
		}
		rep.Metadata.Read += len(batch)
		batch = nil
		return nil
	}
	for _, sha := range shas {
		full, before := asIndexed(root, paths[sha], rows)
		if full == "" {
			continue
		}
		m, err := readMediaMeta(full)
		if err == nil {
			after, statErr := os.Lstat(full)
			if statErr != nil || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
				continue // it changed; the next run indexes it again
			}
		}
		if err != nil {
			rel, _ := filepath.Rel(root, full)
			rep.Metadata.NotRead = append(rep.Metadata.NotRead, indexNote{filepath.ToSlash(rel), err.Error()})
			continue
		}
		if batch = append(batch, metaWrite{sha, m}); len(batch) >= indexBatch {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}
