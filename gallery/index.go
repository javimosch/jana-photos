package gallery

// index creates and rescans the gallery's inventory from a media folder. It only reads
// the media. Without -apply it only reads the database too, and creates nothing.
//
// It writes the files table, its own index_exclude table and the metadata tables (see
// indexmeta.go), nothing else. Trash, rotations and removal records live in other
// databases, which it never opens. A row
// whose file is not there stays: the file may be on a disk that is not here. Only
// -remove-missing removes such rows, and it lists each one.

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

const filesSchema = `
CREATE TABLE IF NOT EXISTS files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL, mtime INTEGER NOT NULL,
	sha256 TEXT, scanned_at INTEGER);
CREATE INDEX IF NOT EXISTS idx_files_sha256 ON files(sha256, size);
CREATE TABLE IF NOT EXISTS index_exclude (path TEXT PRIMARY KEY);`

const indexBatch = 200

const indexUsage = `Usage: jana-photos index -media DIR -db FILE [options]

Creates or rescans the gallery database from a media folder. It never changes media.
Without -apply it is a preview: nothing is written, and no file content is read.

  -media DIR        media folder
  -db FILE          gallery database (created by -apply if absent)
  -apply            write the changes
  -exclude PATH     never add this folder or file (relative to -media); remembered by -apply; repeatable
  -unexclude PATH   forget an exclusion; repeatable
  -remove-missing   also drop the rows whose files are not there (default: keep them)

Not added: files that are not photos or videos, names starting with a dot, symlinks.
A file whose size and modification time match its row is not read again.
-apply also records capture date and camera once per content: JPEG, and video with
ffprobe. Contents that already have a record are left as they are.

Output is one JSON report on stdout. Exit: 0 done, 80 bad arguments, 90 refused
or something missing, 92 done except for the files listed under "failed", 110 error.
`

type indexOptions struct {
	Media, DB          string
	Apply              bool
	RemoveMissing      bool
	Exclude, Unexclude []string
}

type indexNote struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type indexChange struct {
	Path      string `json:"path"`
	OldSHA256 string `json:"oldSha256"`
	SHA256    string `json:"sha256"`
}

type indexRow struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

type indexReport struct {
	OK        bool     `json:"ok"`
	Applied   bool     `json:"applied"`
	Rows      int      `json:"rowsBefore"`
	Unchanged int      `json:"unchanged"`
	New       []string `json:"new"`
	// preview only: size or time differs from the row, so -apply will read the file
	ToCheck  []string      `json:"toCheck"`
	Changed  []indexChange `json:"changed"` // other content under the same name
	Touched  []string      `json:"touched"` // same content, new size or time recorded
	Missing  []indexRow    `json:"missing"` // rows without a file, kept
	Removed  []indexRow    `json:"removed"` // rows without a file, dropped
	Skipped  []indexNote   `json:"skipped"` // not looked at; any rows are kept
	Failed   []indexNote   `json:"failed"`
	Exclude  []string      `json:"excluded"`
	Metadata metaReport    `json:"metadata"`
}

type indexError struct {
	code      int
	kind, msg string
}

func (e *indexError) Error() string { return e.msg }

func refused(kind, format string, a ...any) error {
	return &indexError{90, kind, fmt.Sprintf(format, a...)}
}

func badArgument(format string, a ...any) error {
	return &indexError{80, "invalid_argument", fmt.Sprintf(format, a...)}
}

// cleanExclude accepts a path inside the media folder, in the form rows use.
func cleanExclude(p string) (string, error) {
	c := path.Clean(strings.TrimSuffix(p, "/"))
	if p == "" || c == "." || !filepath.IsLocal(c) {
		return "", badArgument("not a path inside the media folder: %q", p)
	}
	return c, nil
}

func isExcluded(rel string, excluded map[string]bool) bool {
	for p := rel; p != "."; p = path.Dir(p) {
		if excluded[p] {
			return true
		}
	}
	return false
}

func openIndexDB(file, params string) (*sql.DB, error) {
	abs, err := filepath.Abs(file)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: params}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	return db, nil
}

type storedRow struct {
	size, mtime int64
	sha         string
	nullSHA     bool
}

// readInventory returns the rows and exclusions. It refuses a database that holds
// something else, so that index never adds its tables to an unrelated file.
func readInventory(db *sql.DB) (map[string]storedRow, map[string]bool, error) {
	tables := map[string]bool{}
	list, err := db.Query("SELECT name FROM sqlite_master WHERE type = 'table'")
	if err != nil {
		return nil, nil, err
	}
	defer list.Close()
	for list.Next() {
		var n string
		if err := list.Scan(&n); err != nil {
			return nil, nil, err
		}
		tables[n] = true
	}
	if err := list.Err(); err != nil {
		return nil, nil, err
	}
	list.Close()
	rows, excluded := map[string]storedRow{}, map[string]bool{}
	if !tables["files"] {
		if len(tables) > 0 {
			return nil, nil, refused("not_a_gallery_database", "the database has other tables and no files table")
		}
		return rows, excluded, nil
	}
	res, err := db.Query("SELECT relpath, size, mtime, sha256, scanned_at FROM files")
	if err != nil {
		return nil, nil, refused("not_a_gallery_database", "unusable files table: %v", err)
	}
	defer res.Close()
	for res.Next() {
		var p string
		var size, mtime, scanned sql.NullInt64
		var sha sql.NullString
		if err := res.Scan(&p, &size, &mtime, &sha, &scanned); err != nil {
			return nil, nil, refused("not_a_gallery_database", "unreadable row in files: %v", err)
		}
		rows[p] = storedRow{size.Int64, mtime.Int64, sha.String, !sha.Valid}
	}
	if err := res.Err(); err != nil {
		return nil, nil, err
	}
	res.Close()
	if tables["index_exclude"] {
		ex, err := db.Query("SELECT path FROM index_exclude")
		if err != nil {
			return nil, nil, err
		}
		defer ex.Close()
		for ex.Next() {
			var p string
			if err := ex.Scan(&p); err != nil {
				return nil, nil, err
			}
			excluded[p] = true
		}
		if err := ex.Err(); err != nil {
			return nil, nil, err
		}
	}
	return rows, excluded, nil
}

// walkMedia lists the photos and videos under root. unread holds the folders it
// could not look into.
func walkMedia(root string, rep *indexReport) (found []string, unread []string, err error) {
	err = filepath.WalkDir(root, func(full string, d fs.DirEntry, walkErr error) error {
		if full == root {
			return walkErr
		}
		r, err := filepath.Rel(root, full)
		if err != nil {
			return err
		}
		rel := filepath.ToSlash(r)
		if walkErr != nil {
			rep.Skipped = append(rep.Skipped, indexNote{rel, "unreadable: " + walkErr.Error()})
			unread = append(unread, rel)
			return nil
		}
		switch {
		case strings.HasPrefix(d.Name(), "."):
			if d.IsDir() {
				return fs.SkipDir
			}
		case d.Type()&fs.ModeSymlink != 0:
			rep.Skipped = append(rep.Skipped, indexNote{rel, "symlink"})
		case d.Type().IsRegular() && (hasExt(rel, photoExts) || hasExt(rel, videoExts)):
			if !utf8.ValidString(rel) {
				rep.Skipped = append(rep.Skipped, indexNote{strings.ToValidUTF8(rel, "?"), "name is not UTF-8"})
				return nil
			}
			found = append(found, rel)
		}
		return nil
	})
	return found, unread, err
}

// hashStable hashes a file and fails if it changed meanwhile.
func hashStable(full string) (sha string, size, mtime int64, err error) {
	f, err := os.Open(full)
	if err != nil {
		return "", 0, 0, err
	}
	defer f.Close()
	before, err := f.Stat()
	if err != nil {
		return "", 0, 0, err
	}
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, 0, err
	}
	after, err := os.Stat(full)
	if err != nil {
		return "", 0, 0, err
	}
	if n != before.Size() || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return "", 0, 0, errors.New("it changed while being read; run again")
	}
	return hex.EncodeToString(h.Sum(nil)), n, before.ModTime().Unix(), nil
}

type indexWrite struct {
	rel         string
	old         *storedRow // nil: a new row
	sha         string
	size, mtime int64
}

// writeRows adds a batch in one transaction. Others write this table too, so a row
// that someone else added or changed meanwhile is left as it is.
func writeRows(db *sql.DB, batch []indexWrite, rep *indexReport) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var done []indexWrite
	var lost []indexNote
	now := time.Now().Unix()
	for _, w := range batch {
		var res sql.Result
		if w.old == nil {
			res, err = tx.Exec("INSERT OR IGNORE INTO files (relpath, size, mtime, sha256, scanned_at) VALUES (?,?,?,?,?)",
				w.rel, w.size, w.mtime, w.sha, now)
		} else {
			res, err = tx.Exec("UPDATE files SET size = ?, mtime = ?, sha256 = ?, scanned_at = ? WHERE relpath = ? AND COALESCE(sha256,'') = ?",
				w.size, w.mtime, w.sha, now, w.rel, w.old.sha)
		}
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil {
			return err
		} else if n == 0 {
			lost = append(lost, indexNote{w.rel, "its row was written by someone else meanwhile; run again"})
			continue
		}
		done = append(done, w)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, w := range done {
		switch {
		case w.old == nil:
			rep.New = append(rep.New, w.rel)
		case w.old.sha == w.sha || w.old.sha == "":
			rep.Touched = append(rep.Touched, w.rel)
		default:
			rep.Changed = append(rep.Changed, indexChange{w.rel, w.old.sha, w.sha})
		}
	}
	rep.Failed = append(rep.Failed, lost...)
	return nil
}

// buildIndex fills the report as it goes: after an error it says what was written.
func buildIndex(o indexOptions) (rep *indexReport, err error) {
	rep = &indexReport{Applied: o.Apply, New: []string{}, ToCheck: []string{}, Changed: []indexChange{}, Touched: []string{},
		Missing: []indexRow{}, Removed: []indexRow{}, Skipped: []indexNote{}, Failed: []indexNote{}, Exclude: []string{},
		Metadata: metaReport{NotRead: []indexNote{}}}
	root, err := filepath.EvalSymlinks(o.Media)
	if err != nil {
		return rep, refused("media_not_found", "media folder: %v", err)
	}
	if st, err := os.Stat(root); err != nil || !st.IsDir() {
		return rep, refused("media_not_found", "not a folder: %s", o.Media)
	}
	var add, drop []string
	for _, group := range []struct {
		in  []string
		out *[]string
	}{{o.Exclude, &add}, {o.Unexclude, &drop}} {
		for _, p := range group.in {
			c, err := cleanExclude(p)
			if err != nil {
				return rep, err
			}
			*group.out = append(*group.out, c)
		}
	}

	rows, excluded := map[string]storedRow{}, map[string]bool{}
	var ro *sql.DB
	if _, err := os.Stat(o.DB); err == nil {
		if ro, err = openIndexDB(o.DB, "mode=ro&_pragma=busy_timeout(10000)"); err != nil {
			return rep, err
		}
		rows, excluded, err = readInventory(ro)
		if err == nil && !o.Apply {
			var done map[string]metaDone
			if done, err = recorded(ro); err == nil {
				pending, _ := unrecorded(rows, done)
				rep.Metadata.Pending = len(pending)
			}
		}
		if err := errors.Join(err, ro.Close()); err != nil {
			return rep, err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return rep, err
	}
	rep.Rows = len(rows)
	for _, p := range drop {
		delete(excluded, p)
	}
	for _, p := range add {
		excluded[p] = true
	}
	for p := range excluded {
		rep.Exclude = append(rep.Exclude, p)
	}
	sort.Strings(rep.Exclude)

	found, unread, err := walkMedia(root, rep)
	if err != nil {
		return rep, refused("media_unreadable", "media folder: %v", err)
	}

	// Every row is checked against its own file, whatever the walk would add.
	var toRead []string
	var gone []string
	present := 0
	names := make([]string, 0, len(rows))
	for p := range rows {
		names = append(names, p)
	}
	sort.Strings(names)
	for _, p := range names {
		r := rows[p]
		if !filepath.IsLocal(p) {
			rep.Skipped = append(rep.Skipped, indexNote{p, "row points outside the media folder"})
			continue
		}
		st, err := os.Lstat(filepath.Join(root, p))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			gone = append(gone, p)
		case err != nil:
			rep.Skipped = append(rep.Skipped, indexNote{p, "unreadable: " + err.Error()})
			unread = append(unread, p)
		case !st.Mode().IsRegular():
			rep.Skipped = append(rep.Skipped, indexNote{p, "not a regular file"})
		default:
			present++
			if r.sha != "" && st.Size() == r.size && st.ModTime().Unix() == r.mtime {
				rep.Unchanged++
			} else {
				toRead = append(toRead, p)
			}
		}
	}
	var fresh []string
	for _, p := range found {
		if _, known := rows[p]; !known && !isExcluded(p, excluded) {
			fresh = append(fresh, p)
		}
	}
	sort.Strings(fresh)

	if !o.Apply {
		rep.New = append(rep.New, fresh...)
		rep.ToCheck = append(rep.ToCheck, toRead...)
	}
	for _, p := range gone {
		if !o.RemoveMissing || !o.Apply {
			rep.Missing = append(rep.Missing, indexRow{p, rows[p].sha})
		}
	}
	if !o.Apply {
		rep.OK = true
		return rep, nil
	}

	// A wrong or unmounted folder looks like a library whose files are all gone.
	if len(rows) > 0 && present == 0 {
		return rep, refused("wrong_media_folder", "none of the %d rows has its file here: wrong folder, or a disk is not mounted", len(rows))
	}
	if o.RemoveMissing && len(unread) > 0 {
		return rep, refused("media_unreadable", "-remove-missing needs the whole folder readable; see skipped in a preview")
	}

	db, err := openIndexDB(o.DB, "mode=rwc&_pragma=busy_timeout(30000)&_pragma=synchronous(FULL)")
	if err != nil {
		return rep, err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	if _, err := db.Exec(filesSchema); err != nil {
		return rep, err
	}
	for _, p := range drop {
		if _, err := db.Exec("DELETE FROM index_exclude WHERE path = ?", p); err != nil {
			return rep, err
		}
	}
	for _, p := range add {
		if _, err := db.Exec("INSERT OR IGNORE INTO index_exclude (path) VALUES (?)", p); err != nil {
			return rep, err
		}
	}

	// In batches, so that a stopped run keeps what it has read.
	var batch []indexWrite
	for _, p := range append(toRead, fresh...) {
		sha, size, mtime, err := hashStable(filepath.Join(root, p))
		if err != nil {
			rep.Failed = append(rep.Failed, indexNote{p, err.Error()})
			continue
		}
		w := indexWrite{rel: p, sha: sha, size: size, mtime: mtime}
		if old, known := rows[p]; known {
			w.old = &old
		}
		if batch = append(batch, w); len(batch) >= indexBatch {
			if err := writeRows(db, batch, rep); err != nil {
				return rep, err
			}
			batch = nil
		}
	}
	if err := writeRows(db, batch, rep); err != nil {
		return rep, err
	}

	if o.RemoveMissing && len(gone) > 0 {
		if _, err := os.Stat(root); err != nil {
			return rep, refused("media_not_found", "media folder went away, nothing removed: %v", err)
		}
		tx, err := db.Begin()
		if err != nil {
			return rep, err
		}
		defer tx.Rollback()
		var removed []indexRow
		for _, p := range gone {
			if _, err := os.Lstat(filepath.Join(root, p)); !errors.Is(err, fs.ErrNotExist) {
				rep.Failed = append(rep.Failed, indexNote{p, "its file is back or unreadable; row kept"})
				continue
			}
			res, err := tx.Exec("DELETE FROM files WHERE relpath = ? AND COALESCE(sha256,'') = ?", p, rows[p].sha)
			if err != nil {
				return rep, err
			}
			if n, err := res.RowsAffected(); err != nil {
				return rep, err
			} else if n > 0 {
				removed = append(removed, indexRow{p, rows[p].sha})
			}
		}
		if err := tx.Commit(); err != nil {
			return rep, err
		}
		rep.Removed = append(rep.Removed, removed...)
	}
	// last, so that it also covers contents indexed by earlier runs or by uploads
	if err := recordMeta(db, root, rep); err != nil {
		return rep, err
	}
	rep.OK = len(rep.Failed) == 0
	return rep, nil
}

type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// runIndex returns the process exit code.
func runIndex(args []string, stdout, stderr io.Writer) int {
	var o indexOptions
	var exclude, unexclude stringList
	flags := flag.NewFlagSet("index", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	flags.StringVar(&o.Media, "media", "", "")
	flags.StringVar(&o.DB, "db", "", "")
	flags.BoolVar(&o.Apply, "apply", false, "")
	flags.BoolVar(&o.RemoveMissing, "remove-missing", false, "")
	flags.Var(&exclude, "exclude", "")
	flags.Var(&unexclude, "unexclude", "")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, indexUsage)
		return 0
	}
	switch {
	case err != nil:
		err = badArgument("%v", err)
	case flags.NArg() > 0:
		err = badArgument("unexpected argument %q", flags.Arg(0))
	case o.Media == "" || o.DB == "":
		err = badArgument("-media and -db are required")
	}
	var rep *indexReport
	if err == nil {
		o.Exclude, o.Unexclude = exclude, unexclude
		rep, err = buildIndex(o)
	}
	// after an error the report is still worth printing if something was written
	if rep != nil && (err == nil || len(rep.New)+len(rep.Changed)+len(rep.Touched)+rep.Metadata.Read > 0 && rep.Applied) {
		rep.OK = rep.OK && err == nil
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", " ")
		if e := enc.Encode(rep); e != nil && err == nil {
			err = e
		}
	}
	if err != nil {
		code, kind := 110, "internal"
		var known *indexError
		if errors.As(err, &known) {
			code, kind = known.code, known.kind
		}
		json.NewEncoder(stderr).Encode(map[string]any{"ok": false, "error": map[string]any{
			"code": code, "type": kind, "message": err.Error(), "recoverable": false,
			"suggestions": []string{"jana-photos index -help"}}})
		return code
	}
	if !rep.OK {
		return 92
	}
	return 0
}
