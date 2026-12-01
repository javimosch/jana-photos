package hub

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Answers to "do you have this content?". Only "verified" means backed up.
const (
	stateUnknown  = "unknown"  // not in the inventory
	stateIndexed  = "indexed"  // listed, stored file not rehashed yet
	stateVerified = "verified" // a stored file was read and has this hash
	stateBroken   = "broken"   // listed, but no stored file has this content
	statePending  = "pending"  // uploaded, waiting to be imported into the gallery
)

const maxQueue = 20000

type content struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// dbFile is an inventory that may be replaced by renaming a newer snapshot over it.
type dbFile struct {
	path, params string

	mu   sync.Mutex
	db   *sql.DB
	info fs.FileInfo
}

func sqliteURL(p, params string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: params}
	return u.String(), nil
}

func openSQLite(p, params string) (*sql.DB, error) {
	if _, err := os.Stat(p); err != nil {
		return nil, err
	}
	u, err := sqliteURL(p, params)
	if err != nil {
		return nil, err
	}
	return sql.Open("sqlite", u)
}

const readOnly = "mode=ro&_pragma=busy_timeout(5000)"

func (f *dbFile) get() (*sql.DB, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.path == "" { // a fixed handle
		return f.db, nil
	}
	st, err := os.Stat(f.path)
	if err != nil {
		return nil, err
	}
	if f.db != nil && os.SameFile(st, f.info) {
		return f.db, nil
	}
	db, err := openSQLite(f.path, f.params)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec("SELECT relpath, size, sha256 FROM files LIMIT 0"); err != nil {
		db.Close()
		return nil, err
	}
	if f.db != nil {
		old := f.db
		time.AfterFunc(time.Minute, func() { old.Close() }) // queries in flight finish first
	}
	f.db, f.info = db, st
	return db, nil
}

// source is an inventory and the directory its paths are relative to.
type source struct {
	inv  *dbFile
	root string
}

type location struct {
	root, rel string
}

// proof records the file that was hashed. It stops counting when the file changes.
type proof struct {
	location
	mtime int64
	at    time.Time
}

// Checker reads the inventories and rehashes stored files in the background. The
// first source is the gallery (read-only); the uploader adds the hub's own library.
// Proofs are kept in memory and redone after proofTTL.
type Checker struct {
	sources     []source // the gallery only: nothing else counts as backed up
	guard       *Guard   // nil only in tests: is the gallery's disk really there
	bytesPerSec int64    // 0 = unlimited
	proofTTL    time.Duration

	mu     sync.Mutex
	proofs map[content]proof
	broken map[content]time.Time
	queued map[content]bool
	queue  []content
	wake   chan struct{}
}

func OpenChecker(inventory, root string, bytesPerSec int64) (*Checker, error) {
	gallery := &dbFile{path: inventory, params: readOnly}
	if _, err := gallery.get(); err != nil {
		return nil, err
	}
	return &Checker{sources: []source{{gallery, root}}, bytesPerSec: bytesPerSec, proofTTL: 24 * time.Hour,
		proofs: map[content]proof{}, broken: map[content]time.Time{}, queued: map[content]bool{},
		wake: make(chan struct{}, 1)}, nil
}

func pathsIn(ctx context.Context, db *sql.DB, k content) ([]string, error) {
	rows, err := db.QueryContext(ctx, "SELECT relpath FROM files WHERE sha256 = ? AND size = ? LIMIT 20", k.SHA256, k.Size)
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

func locate(ctx context.Context, sources []source, k content) ([]location, error) {
	var out []location
	for _, s := range sources {
		db, err := s.inv.get()
		if err != nil {
			return nil, err
		}
		paths, err := pathsIn(ctx, db, k)
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			out = append(out, location{s.root, p})
		}
	}
	return out, nil
}

// statIn returns a stored file only if it is a regular file inside root.
func statIn(root, rel string) (string, fs.FileInfo, error) {
	if !filepath.IsLocal(rel) {
		return "", nil, errors.New("path outside the root")
	}
	full := filepath.Join(root, rel)
	st, err := os.Lstat(full)
	if err == nil && !st.Mode().IsRegular() {
		err = errors.New("not a regular file")
	}
	return full, st, err
}

// proven returns the proof for k if the file it names is unchanged.
func (c *Checker) proven(k content) (proof, bool) {
	c.mu.Lock()
	p, ok := c.proofs[k]
	c.mu.Unlock()
	if !ok || time.Since(p.at) > c.proofTTL {
		return p, false
	}
	_, st, err := statIn(p.root, p.rel)
	return p, err == nil && st.Size() == k.Size && st.ModTime().UnixNano() == p.mtime
}

// storage fails while the gallery's disk is missing. Nothing proven before still
// counts, and nothing may be concluded from files that cannot be found.
func (c *Checker) storage() error {
	if c.guard == nil {
		return nil
	}
	err := c.guard.Check(c.sources[0].root)
	if err != nil {
		c.mu.Lock()
		clear(c.proofs)
		clear(c.broken)
		c.mu.Unlock()
	}
	return err
}

// State answers from what is already known and queues what still needs hashing.
func (c *Checker) State(ctx context.Context, k content) (string, error) {
	if err := c.storage(); err != nil {
		return "", err
	}
	found, err := locate(ctx, c.sources, k)
	if err != nil {
		return "", err
	}
	if len(found) == 0 {
		return stateUnknown, nil
	}
	if p, ok := c.proven(k); ok {
		// the proof counts only while an inventory still lists that file
		for _, l := range found {
			if l == p.location {
				return stateVerified, nil
			}
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.proofs, k)
	state := stateIndexed
	if at, ok := c.broken[k]; ok {
		state = stateBroken
		if time.Since(at) < time.Hour {
			return state, nil
		}
	}
	if !c.queued[k] && len(c.queue) < maxQueue {
		c.queued[k] = true
		c.queue = append(c.queue, k) // first asked, first hashed: the phone asks newest first
		select {
		case c.wake <- struct{}{}:
		default:
		}
	}
	return state, nil
}

type slowReader struct {
	ctx   context.Context
	r     io.Reader
	rate  int64
	start time.Time
	n     int64
}

func (s *slowReader) Read(p []byte) (int, error) {
	if err := s.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := s.r.Read(p)
	s.n += int64(n)
	if s.rate > 0 {
		if ahead := time.Duration(float64(s.n)/float64(s.rate)*float64(time.Second)) - time.Since(s.start); ahead > 0 {
			select {
			case <-time.After(ahead):
			case <-s.ctx.Done():
			}
		}
	}
	return n, err
}

// hashMatch rehashes stored copies until one matches, and returns it.
func (c *Checker) hashMatch(ctx context.Context, k content, found []location) (location, int64, error) {
	for _, l := range found {
		full, before, err := statIn(l.root, l.rel)
		if err != nil || before.Size() != k.Size {
			continue
		}
		f, err := os.Open(full)
		if err != nil {
			continue
		}
		h := sha256.New()
		_, err = io.Copy(h, &slowReader{ctx: ctx, r: f, rate: c.bytesPerSec, start: time.Now()})
		f.Close()
		if ctx.Err() != nil {
			return location{}, 0, ctx.Err()
		}
		if err != nil || hex.EncodeToString(h.Sum(nil)) != k.SHA256 {
			log.Printf("verify: %q does not match its inventory hash (%v)", l.rel, err)
			continue
		}
		return l, before.ModTime().UnixNano(), nil
	}
	return location{}, 0, nil
}

func (c *Checker) verify(ctx context.Context, k content) error {
	found, err := locate(ctx, c.sources, k)
	if err != nil {
		return err
	}
	l, mtime, err := c.hashMatch(ctx, k, found)
	if err != nil {
		return err
	}
	if err := c.storage(); err != nil {
		return err // "no good copy" would be a guess
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if l.root == "" {
		c.broken[k] = time.Now()
		return nil
	}
	c.proofs[k] = proof{l, mtime, time.Now()}
	delete(c.broken, k)
	return nil
}

// prove records a file that has just been hashed.
func (c *Checker) prove(k content, root, rel string) {
	_, st, err := statIn(root, rel)
	if err != nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.proofs[k] = proof{location{root, rel}, st.ModTime().UnixNano(), time.Now()}
	delete(c.broken, k)
}

// next verifies one queued item; false when there is nothing to do.
func (c *Checker) next(ctx context.Context) bool {
	c.mu.Lock()
	if len(c.queue) == 0 {
		c.mu.Unlock()
		return false
	}
	k := c.queue[0]
	c.queue = c.queue[1:]
	c.mu.Unlock()
	if err := c.verify(ctx, k); err != nil {
		log.Printf("verify: %v", err)
	}
	c.mu.Lock()
	delete(c.queued, k)
	c.mu.Unlock()
	return true
}

// Run hashes one file at a time until ctx ends.
func (c *Checker) Run(ctx context.Context) {
	for ctx.Err() == nil {
		if !c.next(ctx) {
			select {
			case <-c.wake:
			case <-ctx.Done():
			}
		}
	}
}
