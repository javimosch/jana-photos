package hub

// Resumable uploads.
//
//	GET /v1/upload?sha256&size&ns&month&name&mtime            where to continue
//	PUT /v1/upload?...&offset=N        body: the next chunk   append it
//
// The hub never writes to the gallery. It has an inbox: <inbox>/staging for partial
// files, <inbox>/library for complete ones, <inbox>/outbox for the manifests that
// tell the disk host what to copy (place.go).
// An offset is confirmed only after the bytes and the record of them are on disk. A
// complete file is rehashed, then published into the hub's own library and inventory
// in journalled steps that can be repeated: record the destination, hard-link (never
// overwrites), add the row, write the manifest, remove the partial file.
// The inbox must already exist: it is never created, so a missing disk cannot be
// replaced by an empty directory somewhere else.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxChunk    = 1 << 20
	maxFailures = 3
	partTTL     = 7 * 24 * time.Hour
)

const (
	upSend        = "send"        // send bytes from Offset
	upDone        = "done"        // the gallery holds a verified copy: backed up
	upPending     = "pending"     // safe in the inbox, waiting to be imported: NOT backed up
	upWait        = "wait"        // listed already, being verified: ask later
	upRestart     = "restart"     // the assembled file was wrong and was discarded
	upQuarantined = "quarantined" // wrong too many times; retried after partTTL
)

var monthRe = regexp.MustCompile(`^20\d\d-(0[1-9]|1[0-2])$`)

var nsRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

var mediaExt = map[string]bool{".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".bmp": true, ".tif": true,
	".tiff": true, ".webp": true, ".heic": true, ".mp4": true, ".mov": true, ".avi": true, ".mkv": true, ".wmv": true, ".3gp": true}

var errNoSpace = errors.New("not enough disk space on the server")

type uploadSpec struct {
	content
	NS    string `json:"ns"`
	Month string `json:"month"`
	Name  string `json:"name"`
	Mtime int64  `json:"mtime"`
}

// journal is the on-disk record next to a partial file.
type journal struct {
	uploadSpec
	Offset   int64  `json:"offset"`         // bytes confirmed
	Dest     string `json:"dest,omitempty"` // set once publishing has started
	Failures int    `json:"failures,omitempty"`
}

type uploadReply struct {
	State  string `json:"state"`
	Offset int64  `json:"offset"`
}

type Uploader struct {
	inbox, staging, library, outbox string

	guard            Guard
	db               *sql.DB // the hub's own inventory of the library
	checker          *Checker
	minFree, maxSize int64

	locks   sync.Map                // staging key -> *sync.Mutex
	publish sync.Mutex              // one publication at a time: names, duplicates and pruning
	crash   func(step string) error // tests: stop between two publish steps

	mu      sync.Mutex
	removed func(context.Context, string) (bool, error) // nil, or: is this content recorded for removal?

	prepared bool
	down     string // why the inbox is unusable, to log changes only
	rehashed map[content]time.Time
}

const ownSchema = `CREATE TABLE IF NOT EXISTS files (relpath TEXT PRIMARY KEY, size INTEGER NOT NULL,
	mtime INTEGER NOT NULL, sha256 TEXT, scanned_at INTEGER);
	CREATE INDEX IF NOT EXISTS idx_sha ON files(sha256)`

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

func resolved(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// OpenUploader creates the hub's own inventory (on its own disk). It succeeds while
// the inbox is missing: uploads are refused until it is there.
func OpenUploader(c *Checker, ownDB, inbox string, guard Guard, minFree int64) (*Uploader, error) {
	inbox, err := filepath.Abs(inbox)
	if err != nil {
		return nil, err
	}
	media, err := filepath.Abs(c.sources[0].root)
	if err != nil {
		return nil, err
	}
	if within(media, inbox) || within(inbox, media) {
		return nil, errors.New("the inbox and the gallery media must not contain each other")
	}
	// read-write and used first: this also rolls back what a killed hub left half done
	u, err := sqliteURL(ownDB, "mode=rwc&_pragma=busy_timeout(10000)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(ownSchema); err != nil {
		return nil, err
	}
	up := &Uploader{inbox: inbox, staging: filepath.Join(inbox, "staging"), library: filepath.Join(inbox, "library"),
		outbox: filepath.Join(inbox, "outbox"), guard: guard, db: db, checker: c, minFree: minFree,
		maxSize: 20 << 30, rehashed: map[content]time.Time{}}
	if err := up.ready(); err != nil && !errors.Is(err, errUnavailable) {
		return nil, err
	}
	return up, nil
}

// ready is asked before every use of the inbox.
func (u *Uploader) ready() error {
	u.mu.Lock()
	defer u.mu.Unlock()
	err := u.prepare()
	why := ""
	if err != nil {
		why = err.Error()
	}
	if why != u.down {
		if why == "" {
			log.Printf("inbox is available again")
		} else {
			log.Printf("UPLOADS REFUSED: %v", err)
		}
		u.down = why
	}
	return err
}

func (u *Uploader) prepare() error {
	if err := u.guard.Check(u.inbox); err != nil {
		return err
	}
	dirs := []string{u.staging, u.library, u.outbox}
	for _, d := range dirs { // Mkdir, not MkdirAll: the inbox itself is never made
		if err := os.Mkdir(d, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %v", errUnavailable, err)
		}
	}
	if err := u.guard.Check(append(dirs, u.inbox)...); err != nil {
		return err
	}
	if u.prepared {
		return nil
	}
	// temporary files of a killed hub; nothing is being written yet
	for _, pattern := range []string{filepath.Join(u.staging, ".*-*"), filepath.Join(u.outbox, ".tmp-*")} {
		clearTemps(filepath.Dir(pattern), filepath.Base(pattern))
	}
	if err := probeLink(u.staging, u.library); err != nil {
		return fmt.Errorf("%w: cannot hard-link inside the inbox: %v", errUnavailable, err)
	}
	u.prepared = true
	return nil
}

func probeLink(staging, library string) error {
	f, err := os.CreateTemp(staging, ".probe-*")
	if err != nil {
		return err
	}
	f.Close()
	defer os.Remove(f.Name())
	dst := filepath.Join(library, ".probe-"+randomHex(8))
	if err := os.Link(f.Name(), dst); err != nil {
		return err
	}
	return os.Remove(dst)
}

func (u *Uploader) rowsFor(ctx context.Context, where string, args ...any) ([]row, error) {
	res, err := u.db.QueryContext(ctx, "SELECT relpath, size, mtime, sha256 FROM files "+where, args...)
	if err != nil {
		return nil, err
	}
	defer res.Close()
	var out []row
	for res.Next() {
		var r row
		if err := res.Scan(&r.Rel, &r.Size, &r.Mtime, &r.SHA); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, res.Err()
}

// forget drops a library entry that is no longer good, so that the phone sends the
// file again. Only ever with the disk present: an absent disk looks like this too.
func (u *Uploader) forget(ctx context.Context, r row, why string) error {
	if err := u.ready(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(u.library, r.Rel)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.Remove(filepath.Join(u.outbox, r.id())); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if _, err := u.db.ExecContext(ctx, "DELETE FROM files WHERE relpath = ? AND sha256 = ?", r.Rel, r.SHA); err != nil {
		return err
	}
	log.Printf("forgot %s: %s", r.Rel, why)
	return nil
}

func (u *Uploader) isRemoved(ctx context.Context, sha string) (bool, error) {
	if u.removed == nil {
		return false, nil
	}
	return u.removed(ctx, sha)
}

// pending is true while the inbox holds this content, waiting to be imported.
func (u *Uploader) pending(ctx context.Context, k content) (bool, error) {
	if err := u.ready(); err != nil {
		return false, err
	}
	rows, err := u.rowsFor(ctx, "WHERE sha256 = ? AND size = ?", k.SHA256, k.Size)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if _, st, err := statIn(u.library, r.Rel); err == nil && st.Size() == r.Size {
			return true, nil
		}
		if err := u.forget(ctx, r, "the library file is gone or has another size"); err != nil {
			return false, err
		}
	}
	return false, nil
}

// safeName keeps the phone's file name where NTFS allows it.
func safeName(name string) (string, error) {
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`\/:*?"<>|`, r) {
			return '_'
		}
		return r
	}, name)
	name = strings.TrimRight(strings.TrimLeft(name, "."), ". ")
	ext := path.Ext(name)
	if !mediaExt[strings.ToLower(ext)] || len(name) == len(ext) || !utf8.ValidString(name) {
		return "", errors.New("bad file name")
	}
	stem := strings.TrimSuffix(name, ext)
	for len(stem)+len(ext) > 180 {
		_, n := utf8.DecodeLastRuneInString(stem)
		stem = stem[:len(stem)-n]
	}
	return stem + ext, nil
}

func parseSpec(q url.Values, device string) (uploadSpec, error) {
	size, err1 := strconv.ParseInt(q.Get("size"), 10, 64)
	mtime, err2 := strconv.ParseInt(q.Get("mtime"), 10, 64)
	s := uploadSpec{content: content{q.Get("sha256"), size}, NS: q.Get("ns"), Month: q.Get("month"), Mtime: mtime}
	prefix, _, _ := strings.Cut(device, "-")
	if err1 != nil || err2 != nil || size <= 0 || !shaRe.MatchString(s.SHA256) || !monthRe.MatchString(s.Month) ||
		!nsRe.MatchString(s.NS) || !strings.HasPrefix(s.NS, prefix+"-") {
		return s, errors.New("bad upload parameters")
	}
	var err error
	s.Name, err = safeName(q.Get("name"))
	return s, err
}

func (u *Uploader) lock(key string) func() {
	m, _ := u.locks.LoadOrStore(key, &sync.Mutex{})
	m.(*sync.Mutex).Lock()
	return m.(*sync.Mutex).Unlock
}

type slot struct{ part, meta string }

func (u *Uploader) slot(device string, k content) (string, slot) {
	key := fmt.Sprintf("%s.%s-%d", device, k.SHA256, k.Size)
	base := filepath.Join(u.staging, key)
	return key, slot{base + ".part", base + ".json"}
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = d.Sync()
	return errors.Join(err, d.Close())
}

func writeJournal(p string, j *journal) error {
	b, err := json.Marshal(j)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".journal-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

// load returns the journal with the partial file cut back to what is confirmed.
func (u *Uploader) load(s slot, spec uploadSpec) (*journal, error) {
	j := &journal{uploadSpec: spec}
	b, err := os.ReadFile(s.meta)
	if errors.Is(err, fs.ErrNotExist) {
		os.Remove(s.part) // nothing in it was ever confirmed
		return j, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(b, j) != nil || j.content != spec.content {
		os.Remove(s.part)
		os.Remove(s.meta)
		return &journal{uploadSpec: spec}, nil
	}
	if j.Dest != "" {
		return j, nil // publishing: the partial file must not be touched
	}
	var have int64
	if st, err := os.Stat(s.part); err == nil {
		have = st.Size()
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if have < j.Offset {
		j.Offset = have
	} else if have > j.Offset {
		if err := os.Truncate(s.part, j.Offset); err != nil {
			return nil, err
		}
	}
	return j, nil
}

// handle is both requests: chunk is nil when the phone only asks where it stands.
func (u *Uploader) handle(ctx context.Context, device string, spec uploadSpec, offset int64, chunk []byte) (uploadReply, int, error) {
	var no uploadReply
	if err := u.ready(); err != nil {
		return no, http.StatusServiceUnavailable, err
	}
	if err := u.checker.storage(); err != nil {
		return no, http.StatusServiceUnavailable, err
	}
	if spec.Size > u.maxSize {
		return no, http.StatusRequestEntityTooLarge, errors.New("file too large")
	}
	key, s := u.slot(device, spec.content)
	defer u.lock(key)()
	if gone, err := u.isRemoved(ctx, spec.SHA256); err != nil {
		return no, 503, err
	} else if gone {
		os.Remove(s.part)
		os.Remove(s.meta)
		return uploadReply{State: upRemoved}, 200, nil
	}
	j, err := u.load(s, spec)
	if err != nil {
		return no, 500, err
	}
	if j.Dest != "" { // interrupted while publishing: finish that first
		return u.finish(ctx, s, j)
	}
	if j.Failures >= maxFailures {
		return uploadReply{State: upQuarantined}, 200, nil
	}
	state, err := u.checker.State(ctx, spec.content)
	if err != nil {
		return no, 503, err
	}
	switch state {
	case stateVerified:
		os.Remove(s.part)
		os.Remove(s.meta)
		return uploadReply{upDone, spec.Size}, 200, nil
	case stateIndexed:
		return uploadReply{State: upWait}, 200, nil
	}
	if waiting, err := u.pending(ctx, spec.content); err != nil {
		return no, 500, err
	} else if waiting {
		os.Remove(s.part)
		os.Remove(s.meta)
		return uploadReply{upPending, spec.Size}, 200, nil
	}
	if j.Offset == spec.Size {
		return u.finish(ctx, s, j)
	}
	if chunk == nil {
		return uploadReply{upSend, j.Offset}, 200, nil
	}
	if offset != j.Offset { // a repeat or a gap: say where we really are
		return uploadReply{upSend, j.Offset}, 409, nil
	}
	if len(chunk) == 0 || j.Offset+int64(len(chunk)) > spec.Size {
		return no, 400, errors.New("bad chunk length")
	}
	if free, err := freeBytes(u.staging); err != nil {
		return no, 500, err
	} else if free-(spec.Size-j.Offset) < u.minFree {
		return no, http.StatusInsufficientStorage, errNoSpace
	}
	if err := u.append(s, j, chunk); err != nil {
		if errors.Is(err, syscall.ENOSPC) {
			return no, http.StatusInsufficientStorage, errNoSpace
		}
		return no, 500, err
	}
	if j.Offset == spec.Size {
		return u.finish(ctx, s, j)
	}
	return uploadReply{upSend, j.Offset}, 200, nil
}

func freeBytes(dir string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return 0, err
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// append confirms a chunk: data on disk first, then the journal that counts it.
func (u *Uploader) append(s slot, j *journal, chunk []byte) error {
	if j.Offset == 0 { // the journal must exist before there is anything to account for
		if err := writeJournal(s.meta, j); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(s.part, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteAt(chunk, j.Offset)
	if err = errors.Join(err, f.Sync(), f.Close()); err != nil {
		return err // load() cuts off whatever did arrive
	}
	next := *j
	next.Offset += int64(len(chunk))
	if err := writeJournal(s.meta, &next); err != nil {
		return err
	}
	*j = next
	return nil
}

func hashOf(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	_, err = io.Copy(h, f)
	return hex.EncodeToString(h.Sum(nil)), err
}

func (u *Uploader) at(step string) error {
	if u.crash != nil {
		return u.crash(step)
	}
	return nil
}

// finish publishes a complete partial file. Every step can run again after a crash.
func (u *Uploader) finish(ctx context.Context, s slot, j *journal) (uploadReply, int, error) {
	var no uploadReply
	fail := func(err error) (uploadReply, int, error) {
		if errors.Is(err, syscall.ENOSPC) {
			return no, http.StatusInsufficientStorage, errNoSpace
		}
		return no, 500, err
	}
	ctx = context.WithoutCancel(ctx) // a phone that hangs up does not stop this
	u.publish.Lock()
	defer u.publish.Unlock()

	// 0. Recorded for removal while it was arriving: under this lock the answer cannot change.
	if gone, err := u.isRemoved(ctx, j.SHA256); err != nil {
		return fail(err)
	} else if gone {
		os.Remove(s.part)
		os.Remove(s.meta)
		return uploadReply{State: upRemoved}, 200, nil
	}

	// 1. The file to publish: the partial one, or the destination if the partial is gone.
	source := s.part
	if _, err := os.Stat(source); errors.Is(err, fs.ErrNotExist) && j.Dest != "" {
		source = filepath.Join(u.library, j.Dest)
	}
	sum, err := hashOf(source)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	if sum != j.SHA256 {
		// Never delete a destination here: it may not be ours.
		if err := os.Remove(s.part); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fail(err)
		}
		j.Offset, j.Dest = 0, ""
		j.Failures++
		if err := writeJournal(s.meta, j); err != nil {
			return fail(err)
		}
		log.Printf("upload %s/%s: content does not match, discarded (failure %d)", j.NS, j.Name, j.Failures)
		if j.Failures >= maxFailures {
			return uploadReply{State: upQuarantined}, 200, nil
		}
		return uploadReply{State: upRestart}, 200, nil
	}

	// 2. The gallery or another upload may have stored the same content meanwhile.
	if j.Dest == "" {
		state := ""
		found, err := locate(ctx, u.checker.sources, j.content)
		if err != nil {
			return fail(err)
		}
		if len(found) > 0 {
			if err := u.checker.verify(ctx, j.content); err != nil {
				return fail(err)
			}
			if _, ok := u.checker.proven(j.content); ok {
				state = upDone
			}
		}
		if state == "" {
			waiting, err := u.pending(ctx, j.content)
			if err != nil {
				return fail(err)
			}
			if waiting {
				state = upPending
			}
		}
		if state != "" {
			os.Remove(s.part)
			os.Remove(s.meta)
			return uploadReply{state, j.Size}, 200, nil
		}
	}

	// 3. Record the destination, then link. Link fails rather than overwrite.
	linked := false
	if j.Dest != "" {
		if got, err := hashOf(filepath.Join(u.library, j.Dest)); err == nil && got == j.SHA256 {
			linked = true
		}
	}
	if err := u.ready(); err != nil { // hashing took a while
		return no, http.StatusServiceUnavailable, err
	}
	if !linked {
		dest, err := u.freeName(ctx, j)
		if err != nil {
			return fail(err)
		}
		j.Dest = dest
		if err := writeJournal(s.meta, j); err != nil {
			return fail(err)
		}
		if err := u.at("recorded"); err != nil {
			return fail(err)
		}
		if err := os.Link(s.part, filepath.Join(u.library, dest)); err != nil {
			return fail(err)
		}
	}
	full := filepath.Join(u.library, j.Dest)
	if err := syncDir(filepath.Dir(full)); err != nil {
		return fail(err)
	}
	if err := u.at("linked"); err != nil {
		return fail(err)
	}
	if j.Mtime > 0 {
		t := time.Unix(j.Mtime, 0)
		if err := os.Chtimes(full, t, t); err != nil {
			log.Printf("upload %s: mtime: %v", j.Dest, err)
		}
	}

	// 4. One row per path, however often this runs.
	if _, err := u.db.ExecContext(ctx, `INSERT INTO files (relpath, size, mtime, sha256, scanned_at) VALUES (?,?,?,?,?)
		ON CONFLICT(relpath) DO UPDATE SET size=excluded.size, mtime=excluded.mtime, sha256=excluded.sha256`,
		j.Dest, j.Size, j.Mtime, j.SHA256, time.Now().Unix()); err != nil {
		return fail(err)
	}
	m := row{j.Dest, j.Size, j.Mtime, j.SHA256}
	if err := writeJSON(filepath.Join(u.outbox, m.id()), m, 0o644); err != nil {
		return fail(err)
	}
	if err := u.at("indexed"); err != nil {
		return fail(err)
	}

	// 5. Forget the staging files.
	if err := os.Remove(s.part); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fail(err)
	}
	if err := os.Remove(s.meta); err != nil {
		return fail(err)
	}
	u.rehashed[j.content] = time.Now() // under the publish lock
	log.Printf("received %s (%d bytes, hash verified), waiting to be imported", j.Dest, j.Size)
	return uploadReply{upPending, j.Size}, 200, nil
}

// freeName picks a name in the library that no file or row of the hub uses.
func (u *Uploader) freeName(ctx context.Context, j *journal) (string, error) {
	dir := path.Join(j.NS, j.Month)
	if err := ensureDirs(u.library, j.NS, dir); err != nil {
		return "", err
	}
	name, _, err := pickName(ctx, u.db, u.library, dir, j.Name, j.SHA256, nil)
	return name, err
}

// ensureDirs creates each directory below root, refusing symlinks.
func ensureDirs(root string, dirs ...string) error {
	for _, d := range dirs {
		full := filepath.Join(root, d)
		if err := os.Mkdir(full, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return err
		}
		if st, err := os.Lstat(full); err != nil || !st.IsDir() {
			return fmt.Errorf("%s is not a directory", d)
		}
		if err := syncDir(filepath.Dir(full)); err != nil {
			return err
		}
	}
	return nil
}

// namesIn lists the lower-cased names an inventory has directly or below dir/.
func namesIn(ctx context.Context, db *sql.DB, dir string) (map[string]bool, error) {
	if db == nil {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT relpath FROM files WHERE relpath >= ? AND relpath < ?", dir+"/", dir+"0") // '0' follows '/'
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]bool{}
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out[strings.ToLower(strings.TrimPrefix(p, dir+"/"))] = true
	}
	return out, rows.Err()
}

// pickName returns dir/name, or a variant, that neither the inventory nor the disk
// uses, ignoring case as NTFS does. If adopt accepts a file already there that has
// no row, that name is returned with adopted=true.
func pickName(ctx context.Context, db *sql.DB, root, dir, name, sha string, adopt func(full string) bool) (rel string, adopted bool, err error) {
	rows, err := namesIn(ctx, db, dir)
	if err != nil {
		return "", false, err
	}
	entries, err := os.ReadDir(filepath.Join(root, dir))
	if err != nil {
		return "", false, err
	}
	onDisk := map[string]string{}
	for _, e := range entries {
		onDisk[strings.ToLower(e.Name())] = e.Name()
	}
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for n := 0; n < 100; n++ {
		try := name
		if n == 1 {
			try = stem + "__" + sha[:12] + ext
		} else if n > 1 {
			try = fmt.Sprintf("%s__%s_%d%s", stem, sha[:12], n, ext)
		}
		if rows[strings.ToLower(try)] {
			continue
		}
		there, exists := onDisk[strings.ToLower(try)]
		if !exists {
			return dir + "/" + try, false, nil
		}
		if adopt != nil && there == try && adopt(filepath.Join(root, dir, try)) {
			return dir + "/" + try, true, nil
		}
	}
	return "", false, errors.New("no free file name")
}

// Prune removes library copies that the gallery now holds: only after rehashing the
// gallery's own file. Returns how many were removed.
func (u *Uploader) Prune(ctx context.Context) (int, error) {
	if err := errors.Join(u.ready(), u.checker.storage()); err != nil {
		return 0, err
	}
	all, err := u.rowsFor(ctx, "")
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range all {
		k := content{r.SHA, r.Size}
		found, err := locate(ctx, u.checker.sources, k)
		if err != nil {
			return n, err
		}
		if len(found) == 0 {
			continue
		}
		kept, mtime, err := u.checker.hashMatch(ctx, k, found)
		if err != nil {
			return n, err
		}
		if kept.root == "" {
			continue
		}
		removed, err := u.drop(ctx, r, kept)
		if err != nil {
			return n, err
		}
		if removed {
			u.checker.mu.Lock()
			u.checker.proofs[k] = proof{kept, mtime, time.Now()}
			u.checker.mu.Unlock()
			n++
		}
	}
	return n, nil
}

func (u *Uploader) drop(ctx context.Context, r row, kept location) (bool, error) {
	u.publish.Lock()
	defer u.publish.Unlock()
	if err := errors.Join(u.ready(), u.checker.storage()); err != nil {
		return false, err
	}
	mine := filepath.Join(u.library, r.Rel)
	// two paths to one directory (bind mounts) would make "the other copy" this one
	a, errA := os.Stat(filepath.Dir(mine))
	b, errB := os.Stat(filepath.Dir(filepath.Join(kept.root, kept.rel)))
	if errB != nil || (errA == nil && os.SameFile(a, b)) {
		return false, nil
	}
	return true, u.forget(ctx, r, "the gallery holds a verified copy at "+kept.rel)
}

// reconcile keeps manifests in step with the library and, once a day per file,
// rehashes what waits there: containers can change the inbox, and the disk host refuses a
// damaged file, which must then be uploaded again.
func (u *Uploader) reconcile(ctx context.Context, now time.Time) error {
	u.publish.Lock()
	defer u.publish.Unlock()
	if err := u.ready(); err != nil {
		return err
	}
	rows, err := u.rowsFor(ctx, "")
	if err != nil {
		return err
	}
	wanted := map[string]bool{}
	for _, r := range rows {
		k := content{r.SHA, r.Size}
		if now.Sub(u.rehashed[k]) >= 24*time.Hour {
			ok, _, err := u.checker.hashMatch(ctx, k, []location{{u.library, r.Rel}})
			if err != nil {
				return err
			}
			if ok.root == "" {
				if err := u.forget(ctx, r, "the library file is missing or damaged"); err != nil {
					return err
				}
				continue
			}
			u.rehashed[k] = now
		}
		wanted[r.id()] = true
		if _, err := os.Stat(filepath.Join(u.outbox, r.id())); errors.Is(err, fs.ErrNotExist) {
			if err := writeJSON(filepath.Join(u.outbox, r.id()), r, 0o644); err != nil {
				return err
			}
		}
	}
	have, err := filepath.Glob(filepath.Join(u.outbox, "*.json"))
	if err != nil {
		return err
	}
	for _, f := range have {
		if !wanted[filepath.Base(f)] {
			os.Remove(f)
		}
	}
	return nil
}

// Sweep finishes interrupted publications and removes abandoned partial files.
func (u *Uploader) Sweep(ctx context.Context, now time.Time) {
	if u.ready() != nil {
		return // already logged
	}
	entries, err := os.ReadDir(u.staging)
	if err != nil {
		log.Printf("sweep: %v", err)
		return
	}
	for _, e := range entries {
		full := filepath.Join(u.staging, e.Name())
		info, err := e.Info()
		if err != nil {
			continue
		}
		old := now.Sub(info.ModTime()) > partTTL
		key, isMeta := strings.CutSuffix(e.Name(), ".json")
		if !isMeta {
			orphan := strings.HasPrefix(e.Name(), ".") // temporary journal or probe
			if base, ok := strings.CutSuffix(full, ".part"); ok {
				_, err := os.Stat(base + ".json")
				orphan = errors.Is(err, fs.ErrNotExist)
			}
			if orphan && old {
				os.Remove(full)
			}
			continue
		}
		unlock := u.lock(key)
		s := slot{filepath.Join(u.staging, key+".part"), full}
		var j journal
		if b, err := os.ReadFile(full); err == nil && json.Unmarshal(b, &j) == nil && j.Dest != "" {
			if _, _, err := u.finish(ctx, s, &j); err != nil {
				log.Printf("sweep: could not finish %s: %v", j.Dest, err)
			}
		} else if err == nil && old {
			os.Remove(s.part)
			os.Remove(s.meta)
		}
		unlock()
	}
	if err := u.reconcile(ctx, now); err != nil {
		log.Printf("reconcile: %v", err)
	}
}

func (u *Uploader) Run(ctx context.Context, prune bool) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		u.Sweep(ctx, time.Now())
		if prune {
			if _, err := u.Prune(ctx); err != nil {
				log.Printf("prune: %v", err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// serveUpload allows one request per device at a time: uploads are meant to be gentle.
func (h *Hub) serveUpload(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if h.uploader == nil {
		http.Error(w, "uploads are not enabled on this hub", http.StatusForbidden)
		return
	}
	if _, busy := h.uploading.LoadOrStore(name, true); busy {
		http.Error(w, "one upload at a time", http.StatusTooManyRequests)
		return
	}
	defer h.uploading.Delete(name)
	q := r.URL.Query()
	spec, err := parseSpec(q, name)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	var chunk []byte
	var offset int64
	if r.Method == http.MethodPut {
		offset, err = strconv.ParseInt(q.Get("offset"), 10, 64)
		if err == nil {
			http.NewResponseController(w).SetReadDeadline(time.Now().Add(2 * time.Minute)) // slow links
			chunk, err = io.ReadAll(http.MaxBytesReader(w, r.Body, maxChunk))
		}
		if err != nil || len(chunk) == 0 {
			http.Error(w, "bad chunk", http.StatusBadRequest)
			return
		}
	}
	reply, code, err := h.uploader.handle(r.Context(), name, spec, offset, chunk)
	if err != nil {
		log.Printf("%s: upload %s/%s: %v", name, spec.NS, spec.Name, err)
		msg := "upload failed on the server"
		if code < 500 || code == http.StatusInsufficientStorage {
			msg = err.Error()
		}
		// whatever failed, say so if it is because the disk went away
		if errors.Is(err, errUnavailable) || h.uploader.ready() != nil {
			code, msg = http.StatusServiceUnavailable, "server storage unavailable"
		}
		http.Error(w, msg, code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(reply)
}
