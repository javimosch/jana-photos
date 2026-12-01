package gallery

import (
	"database/sql"
	"fmt"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

type DB struct {
	conn *sql.DB
	items          string // listing source, see assignments.go
	hasAssignments bool
	hasDevices     bool // see devices.go
}

type FileRecord struct {
	RelPath   string `json:"relpath"`
	Size      int64  `json:"size"`
	Mtime     int64  `json:"mtime"`
	SHA256    string `json:"sha256"`
	ScannedAt int64  `json:"scanned_at"`
	Source    string `json:"source,omitempty"` // "local" | "replica" (set by handlers)
	Date      string `json:"date,omitempty"`   // "YYYY-MM-DD HH:MM:SS", see dates.go
	Month     string `json:"month,omitempty"`  // gallery month, "YYYY-MM"
}

type BrowseResult struct {
	Files     []FileRecord `json:"files"`
	NextCursor string      `json:"next_cursor"`
	Total     int          `json:"total"`
}

type DupeGroup struct {
	SHA256  string       `json:"sha256"`
	Count   int          `json:"count"`
	Size    int64        `json:"size"`
	Files   []FileRecord `json:"files"`
}

type Stats struct {
	TotalFiles   int   `json:"total_files"`
	TotalSize    int64 `json:"total_size"`
	DupeGroups   int   `json:"dupe_groups"`
	DupeFiles    int   `json:"dupe_files"`
	DupeSize     int64 `json:"dupe_size"`
	MisfiledCount int  `json:"misfiled_count"`
	MisfiledSize int64 `json:"misfiled_size"`
	HiddenFiles  int   `json:"hidden_files"`
	Categories   []CategoryStat `json:"categories"`
}

type CategoryStat struct {
	Category string `json:"category"`
	Count    int    `json:"count"`
	Size     int64  `json:"size"`
}

func OpenDB(path string) (*DB, error) {
	// the inventory is written while the gallery runs: wait for a commit, do not fail
	conn, err := sql.Open("sqlite", path+"?mode=ro&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}
	conn.SetMaxOpenConns(4)
	if err := conn.Ping(); err != nil {
		return nil, fmt.Errorf("ping db: %w", err)
	}
	d := &DB{conn: conn}
	if err := d.detectAssignments(); err != nil {
		return nil, fmt.Errorf("check assignments: %w", err)
	}
	if err := d.detectDevices(); err != nil {
		return nil, fmt.Errorf("check devices: %w", err)
	}
	return d, nil
}

func (d *DB) Close() error {
	return d.conn.Close()
}

// MediaFilter excludes photos and/or videos from a listing. The zero value
// shows everything, including files that are neither.
type MediaFilter struct {
	HidePhotos bool
	HideVideos bool
	JunkOnly   bool // list only what the junk filter would hide
	Group      string // folder group from -groups
	AssignedOnly bool // only assigned files, junk included
	Device       string // camera model, or unknownDevice
	IncludeJunk  bool   // add junk to what the photo and video choices show
	MediaOnly    bool   // photos and videos with a known content, nothing else
	BySize       bool   // largest first instead of newest first
	Mine         *Mine  // only one account's entries, see owners.go
	// Name keeps files whose filename (not folder) contains it, ignoring case.
	// A name search also covers junk, so an existing file is never reported missing.
	Name string
}

var (
	photoExts = []string{"jpg", "jpeg", "png", "gif", "bmp", "tif", "tiff", "webp", "heic"}
	videoExts = []string{"mp4", "mov", "avi", "mkv", "wmv", "3gp"}
)

func extCondition(exts []string) string {
	parts := make([]string, len(exts))
	for i, e := range exts {
		parts[i] = "lower(relpath) LIKE '%." + e + "'"
	}
	return "(" + strings.Join(parts, " OR ") + ")"
}

func (m MediaFilter) condition() string {
	switch {
	case m.HidePhotos && m.HideVideos:
		return "1=0"
	case m.HidePhotos:
		return extCondition(videoExts)
	case m.HideVideos:
		return extCondition(photoExts)
	}
	return ""
}

func (d *DB) Browse(category, yearMonth, cursor string, limit int, hideJunk bool, hasFace bool, faceDB *FaceDB, media ...MediaFilter) (*BrowseResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var conditions []string
	var args []interface{}
	conditions = append(conditions, "visible(relpath)")

	if category != "" {
		conditions = append(conditions, "vpath LIKE ? || '/%'")
		args = append(args, category)
	}
	if yearMonth != "" {
		conditions = append(conditions, "month = ?")
		args = append(args, yearMonth)
	}
	for _, m := range media {
		// with junk added and photos off, the media choice is built with the junk rule
		if m.IncludeJunk && m.HidePhotos {
			continue
		}
		if c := m.condition(); c != "" {
			conditions = append(conditions, c)
		}
	}
	// Junk filter: hide images < 50KB, or 50-1000KB images without a detected face.
	// Videos and images >= 1000KB are never junk.
	faceSHAs := ""
	if faceDB != nil && (hideJunk || hasFace || (len(media) > 0 && (media[0].JunkOnly || media[0].IncludeJunk))) {
		faceSHAs = faceDB.faceSHASet()
	}

	if len(media) > 0 && media[0].Group != "" {
		conditions = append(conditions, "folder_group(vpath) = ?")
		args = append(args, media[0].Group)
	}
	if len(media) > 0 && media[0].Device != "" {
		c, a := d.deviceCondition(media[0].Device)
		conditions = append(conditions, c)
		args = append(args, a...)
	}
	if len(media) > 0 && media[0].MediaOnly {
		conditions = append(conditions, "("+extCondition(photoExts)+" OR "+extCondition(videoExts)+") AND length(sha256) = 64")
	}
	if len(media) > 0 && media[0].Mine != nil {
		c, a := d.mineCondition(*media[0].Mine)
		conditions = append(conditions, c)
		args = append(args, a...)
	}
	junkOnly := len(media) > 0 && media[0].JunkOnly
	if len(media) > 0 && media[0].Name != "" {
		// The filename is relpath minus everything up to the last '/'. instr, not
		// LIKE, so '_' and '%' are literal.
		conditions = append(conditions, "instr(lower(replace(relpath, rtrim(relpath, replace(relpath, '/', '')), '')), lower(?)) > 0")
		args = append(args, media[0].Name)
		hideJunk, junkOnly = false, false
	}
	var filter MediaFilter
	if len(media) > 0 {
		filter = media[0]
	}
	// Extra copies are collapsed, except in a name search: copies can have
	// different names, and a search must never report an existing name missing.
	if filter.Name == "" {
		conditions = append(conditions, "shown")
	}
	if filter.AssignedOnly {
		conditions = append(conditions, "assigned")
		hideJunk, junkOnly = false, false
	}
	if filter.IncludeJunk {
		hideJunk, junkOnly = false, false
	}
	junkPlus := filter.IncludeJunk && filter.HidePhotos // junk photos, maybe plus videos
	if hideJunk || junkOnly || junkPlus {
		keep := `(
			NOT (lower(relpath) LIKE '%.jpg' OR lower(relpath) LIKE '%.jpeg' OR lower(relpath) LIKE '%.png'
				OR lower(relpath) LIKE '%.gif' OR lower(relpath) LIKE '%.bmp' OR lower(relpath) LIKE '%.tif' OR lower(relpath) LIKE '%.tiff')
			OR size >= 51200
		)`
		if faceSHAs != "" {
			keep = `(
			NOT (lower(relpath) LIKE '%.jpg' OR lower(relpath) LIKE '%.jpeg' OR lower(relpath) LIKE '%.png'
				OR lower(relpath) LIKE '%.gif' OR lower(relpath) LIKE '%.bmp' OR lower(relpath) LIKE '%.tif' OR lower(relpath) LIKE '%.tiff')
			OR size >= 1024000
			OR (size >= 51200 AND sha256 IN (` + faceSHAs + `))
		)`
		}
		if junkOnly || junkPlus {
			keep = "NOT COALESCE(" + keep + ", 0)"
		}
		if junkPlus && !filter.HideVideos {
			keep = "(" + keep + " OR " + extCondition(videoExts) + ")"
		}
		conditions = append(conditions, keep)
	}

	// Has-face filter: only show files whose sha256 has at least one detected face
	if hasFace {
		if faceSHAs != "" {
			conditions = append(conditions, "sha256 IN ("+faceSHAs+")")
		} else {
			// No faces DB — filter matches nothing
			conditions = append(conditions, "1=0")
		}
	}

	// total count: every filter except the cursor
	// counted alongside the page query: each one scans the listing
	var total int
	var countErr error
	var counting sync.WaitGroup
	countSQL, countArgs := "SELECT COUNT(*) FROM "+d.items+" WHERE "+strings.Join(conditions, " AND "), append([]interface{}(nil), args...)
	counting.Add(1)
	go func() {
		defer counting.Done()
		countErr = d.conn.QueryRow(countSQL, countArgs...).Scan(&total)
	}()
	defer counting.Wait()

	// Newest first; files without a month come last. The cursor is the last
	// file's real path.
	key, order := "month, taken, relpath", "month DESC, taken DESC, relpath DESC"
	if filter.BySize {
		key, order = "size, relpath", "size DESC, relpath DESC"
	}
	if cursor != "" {
		conditions = append(conditions, "("+key+") < (SELECT "+key+" FROM "+d.items+" WHERE relpath = ?)")
		args = append(args, cursor)
	}
	where := " WHERE " + strings.Join(conditions, " AND ")

	query := "SELECT relpath, size, mtime, COALESCE(sha256,''), COALESCE(scanned_at,0), taken, month FROM " + d.items +
		where + " ORDER BY " + order + " LIMIT ?"
	args = append(args, limit+1)

	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, fmt.Errorf("browse query: %w", err)
	}
	defer rows.Close()

	var files []FileRecord
	for rows.Next() {
		var f FileRecord
		rows.Scan(&f.RelPath, &f.Size, &f.Mtime, &f.SHA256, &f.ScannedAt, &f.Date, &f.Month)
		files = append(files, f)
	}

	counting.Wait()
	if countErr != nil {
		return nil, fmt.Errorf("browse count: %w", countErr)
	}
	result := &BrowseResult{Total: total}
	if len(files) > limit {
		result.NextCursor = files[limit-1].RelPath
		files = files[:limit]
	}
	result.Files = files
	return result, nil
}

func maybeCursor(cursor string) int {
	if cursor != "" {
		return 1
	}
	return 0
}

func (d *DB) Search(query string, limit int) ([]FileRecord, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := d.conn.Query(
		"SELECT relpath, size, mtime, COALESCE(sha256,''), COALESCE(scanned_at,0) FROM files WHERE visible(relpath) AND relpath LIKE ? ORDER BY relpath LIMIT ?",
		"%"+query+"%", limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var files []FileRecord
	for rows.Next() {
		var f FileRecord
		rows.Scan(&f.RelPath, &f.Size, &f.Mtime, &f.SHA256, &f.ScannedAt)
		files = append(files, f)
	}
	return files, nil
}

func (d *DB) GetBySHA(sha string) (*FileRecord, error) {
	var f FileRecord
	err := d.conn.QueryRow(
		"SELECT relpath, size, mtime, COALESCE(sha256,''), COALESCE(scanned_at,0) FROM files WHERE sha256 = ? LIMIT 1",
		sha).Scan(&f.RelPath, &f.Size, &f.Mtime, &f.SHA256, &f.ScannedAt)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (d *DB) GetByRelPath(relpath string) (*FileRecord, error) {
	var f FileRecord
	err := d.conn.QueryRow(
		"SELECT relpath, size, mtime, COALESCE(sha256,''), COALESCE(scanned_at,0) FROM files WHERE relpath = ?",
		relpath).Scan(&f.RelPath, &f.Size, &f.Mtime, &f.SHA256, &f.ScannedAt)
	if err != nil {
		return nil, err
	}
	return &f, nil
}

func (d *DB) DupeGroups(limit, offset int) ([]DupeGroup, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := d.conn.Query(
		`SELECT sha256, COUNT(*) as cnt, SUM(size) as total_size
		 FROM files WHERE visible(relpath) AND sha256 IS NOT NULL AND sha256 != ''
		 GROUP BY sha256 HAVING cnt > 1
		 ORDER BY total_size DESC LIMIT ? OFFSET ?`,
		limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var groups []DupeGroup
	for rows.Next() {
		var g DupeGroup
		rows.Scan(&g.SHA256, &g.Count, &g.Size)
		groups = append(groups, g)
	}
	return groups, nil
}

func (d *DB) DupeFiles(sha string) ([]FileRecord, error) {
	rows, err := d.conn.Query(
		"SELECT relpath, size, mtime, COALESCE(sha256,''), COALESCE(scanned_at,0) FROM files WHERE visible(relpath) AND sha256 = ? ORDER BY relpath",
		sha)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var files []FileRecord
	for rows.Next() {
		var f FileRecord
		rows.Scan(&f.RelPath, &f.Size, &f.Mtime, &f.SHA256, &f.ScannedAt)
		files = append(files, f)
	}
	return files, nil
}

func (d *DB) GetStats() (*Stats, error) {
	s := &Stats{}

	d.conn.QueryRow("SELECT COUNT(*), COALESCE(SUM(size),0) FROM files WHERE visible(relpath)").Scan(&s.TotalFiles, &s.TotalSize)
	d.conn.QueryRow("SELECT COUNT(*), COALESCE(SUM(s),0) FROM (SELECT sha256, COUNT(*) c, SUM(size) s FROM files WHERE visible(relpath) AND sha256 != '' GROUP BY sha256 HAVING c > 1)").Scan(&s.DupeGroups, &s.DupeSize)
	d.conn.QueryRow("SELECT COALESCE(SUM(c),0) FROM (SELECT COUNT(*) c FROM files WHERE visible(relpath) AND sha256 != '' GROUP BY sha256 HAVING c > 1)").Scan(&s.DupeFiles)

	// misfiled from flagged_dupes (if table exists)
	d.conn.QueryRow("SELECT COUNT(*), COALESCE(SUM(size),0) FROM flagged_dupes WHERE visible(relpath) AND reason='misfiled'").Scan(&s.MisfiledCount, &s.MisfiledSize)

	// categories
	rows, err := d.conn.Query(
		`SELECT substr(vpath, 1, instr(vpath, '/') - 1) AS cat, COUNT(*), SUM(size)
		 FROM ` + d.items + ` WHERE visible(relpath) AND instr(vpath, '/') > 0 AND substr(vpath, 1, instr(vpath, '/') - 1) != ''
		 GROUP BY cat ORDER BY SUM(size) DESC`)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var c CategoryStat
			rows.Scan(&c.Category, &c.Count, &c.Size)
			s.Categories = append(s.Categories, c)
		}
	}

	return s, nil
}

func (d *DB) Categories() ([]string, error) {
	rows, err := d.conn.Query(
		"SELECT DISTINCT substr(vpath, 1, instr(vpath, '/') - 1) FROM " + d.items + " WHERE visible(relpath) AND instr(vpath, '/') > 0 AND substr(vpath, 1, instr(vpath, '/') - 1) != '' ORDER BY 1")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var cats []string
	for rows.Next() {
		var c string
		rows.Scan(&c)
		cats = append(cats, c)
	}
	return cats, nil
}

func (d *DB) YearMonths(category string, group ...string) ([]string, error) {
	query := `SELECT DISTINCT month FROM ` + d.items + ` WHERE visible(relpath) AND month <> ''`
	var args []interface{}
	if category != "" {
		query += ` AND vpath LIKE ? || '/%'`
		args = append(args, category)
	}
	if len(group) > 0 && group[0] != "" {
		query += ` AND folder_group(vpath) = ?`
		args = append(args, group[0])
	}
	if len(group) > 1 && group[1] != "" {
		c, a := d.deviceCondition(group[1])
		query += " AND " + c
		args = append(args, a...)
	}
	query += " ORDER BY 1 DESC"

	rows, err := d.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var yms []string
	for rows.Next() {
		var ym string
		rows.Scan(&ym)
		yms = append(yms, ym)
	}
	return yms, nil
}

func (d *DB) UniqueSHA256Count() (int, error) {
	var count int
	err := d.conn.QueryRow("SELECT COUNT(DISTINCT sha256) FROM files WHERE sha256 != ''").Scan(&count)
	return count, err
}

// AllRelPaths returns every indexed relpath, hidden ones included.
func (d *DB) AllRelPaths() ([]string, error) {
	rows, err := d.conn.Query("SELECT relpath FROM files")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (d *DB) ScanProgress() (int, int) {
	var done int
	var total int
	d.conn.QueryRow("SELECT COUNT(*) FROM files WHERE sha256 IS NOT NULL AND sha256 != ''").Scan(&done)
	d.conn.QueryRow("SELECT COUNT(*) FROM files").Scan(&total)
	return done, total
}

func ts() string {
	return time.Now().UTC().Format(time.RFC3339)
}
