package hub

// register runs where the gallery's database is (the gallery host). It adds a row for each
// file the disk host placed, after rehashing it through the read-only media mount. It writes
// the database and nothing on the media disk. Nothing records progress: a row that
// exists is skipped, so a killed run is simply run again.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

const registerBatch = 50

type RegisterConfig struct {
	Gallery, Media string
	MediaGuard     Guard
	Backup         string // copy of the gallery inventory made before the first write
	Apply          bool
	Limit          int
	KeepFree       int64 // do not make the backup if less than this would stay free

	blocked func(context.Context, string) (bool, error) // nil, or: recorded for removal?

	crash func(step string) error // tests
}

type RegisterReport struct {
	Applied    bool     `json:"applied"`
	Pending    []string `json:"pending,omitempty"` // dry run
	Added      []string `json:"added,omitempty"`
	Registered int      `json:"alreadyRegistered"`
	Duplicates []string `json:"duplicates,omitempty"` // placed, but the gallery already has the content elsewhere
	Failed     []string `json:"failed,omitempty"`
}

// RecoverInventory rolls back what a killed writer left half done. Only a writer can
// do that: until then read-only readers of the database, the gallery included, fail.
func RecoverInventory(inventory string) error {
	db, err := openSQLite(inventory, "mode=rw&_pragma=busy_timeout(10000)")
	if err != nil {
		return err
	}
	var n int
	return errors.Join(db.QueryRow("SELECT COUNT(*) FROM sqlite_master").Scan(&n), db.Close())
}

func lockFile(p string) (func(), error) {
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another run is in progress")
	}
	return func() { f.Close() }, nil
}

// galleryHolds is true when a gallery row has this content and its file really does.
// A row alone is not enough: some rows are for disks that are not here.
func galleryHolds(ctx context.Context, db *sql.DB, media string, k content) (bool, error) {
	paths, err := pathsIn(ctx, db, k)
	if err != nil {
		return false, err
	}
	for _, p := range paths {
		if full, st, err := statIn(media, p); err == nil && st.Size() == k.Size {
			if sum, err := hashOf(full); err == nil && sum == k.SHA256 {
				return true, nil
			}
		}
	}
	return false, nil
}

func (c *RegisterConfig) step(s string) error {
	if c.crash != nil {
		return c.crash(s)
	}
	return nil
}

// commit adds a batch in one transaction. A plain INSERT: a row someone else added
// meanwhile fails the batch instead of being replaced.
func commit(ctx context.Context, c RegisterConfig, db *sql.DB, batch []row) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, r := range batch {
		if _, err := tx.ExecContext(ctx, "INSERT INTO files (relpath, size, mtime, sha256, scanned_at) VALUES (?,?,?,?,?)",
			r.Rel, r.Size, r.Mtime, r.SHA, now); err != nil {
			return err
		}
	}
	if err := c.step("inserted"); err != nil {
		return err
	}
	// rows must not appear for a disk that has gone since the files were read
	if err := c.MediaGuard.Check(c.Media); err != nil {
		return err
	}
	return tx.Commit()
}

func receipts(c RegisterConfig) ([]row, []string, error) {
	d, err := os.Open(filepath.Join(c.Media, receiptDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil // nothing has been placed yet
	}
	if err != nil {
		return nil, nil, err
	}
	defer d.Close()
	names, err := listJSON(d)
	if err != nil {
		return nil, nil, err
	}
	sort.Strings(names)
	var out []row
	var bad []string
	for _, n := range names {
		var r row
		raw, err := os.ReadFile(filepath.Join(c.Media, receiptDir, n))
		if err == nil {
			err = json.Unmarshal(raw, &r)
		}
		if err == nil {
			err = checkRow(r)
		}
		if err != nil || r.id() != n {
			bad = append(bad, fmt.Sprintf("receipt %.80q: %v", n, err))
			continue
		}
		out = append(out, r)
	}
	return out, bad, nil
}

// Register is a dry run unless cfg.Apply: then it changes the gallery's database.
func Register(ctx context.Context, c RegisterConfig) (rep RegisterReport, err error) {
	rep.Applied = c.Apply
	// before anything: a missing disk must leave the database untouched
	if err := c.MediaGuard.Check(c.Media); err != nil {
		return rep, err
	}
	params := readOnly
	if c.Apply {
		unlock, err := lockFile(c.Gallery + ".register-lock")
		if err != nil {
			return rep, err
		}
		defer unlock()
		if err := RecoverInventory(c.Gallery); err != nil {
			return rep, err
		}
		params = "mode=rw&_pragma=busy_timeout(30000)&_pragma=synchronous(FULL)"
	}
	all, bad, err := receipts(c)
	if err != nil {
		return rep, err
	}
	rep.Failed = bad
	db, err := openSQLite(c.Gallery, params)
	if err != nil {
		return rep, err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var batch []row
	backedUp := false
	chosen := map[content]bool{}
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		if c.Backup != "" && !backedUp {
			if _, err := RefreshSnapshot(c.Gallery, c.Backup, c.KeepFree); err != nil {
				return fmt.Errorf("backup failed, nothing added: %w", err)
			}
			backedUp = true
		}
		if err := commit(ctx, c, db, batch); err != nil {
			return err
		}
		for _, r := range batch {
			rep.Added = append(rep.Added, r.Rel)
		}
		batch = nil
		return c.step("committed")
	}
	taken := 0
	for _, r := range all {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if c.Limit > 0 && taken >= c.Limit {
			break
		}
		var sha string
		switch err := db.QueryRowContext(ctx, "SELECT COALESCE(sha256,'') FROM files WHERE relpath = ?", r.Rel).Scan(&sha); {
		case err == nil && sha == r.SHA:
			rep.Registered++ // the cheap path: this runs on a timer
			continue
		case err == nil:
			rep.Failed = append(rep.Failed, r.Rel+": the gallery has another file under this name")
			continue
		case !errors.Is(err, sql.ErrNoRows):
			return rep, err
		}
		if c.blocked != nil {
			if gone, err := c.blocked(ctx, r.SHA); err != nil {
				return rep, err
			} else if gone {
				continue
			}
		}
		if err := c.MediaGuard.Check(c.Media); err != nil {
			return rep, err
		}
		k := content{r.SHA, r.Size}
		held, err := galleryHolds(ctx, db, c.Media, k)
		if err != nil {
			return rep, err
		}
		if held || chosen[k] {
			rep.Duplicates = append(rep.Duplicates, r.Rel)
			continue
		}
		full, st, err := statIn(c.Media, r.Rel)
		sum := ""
		if err == nil && st.Size() == r.Size {
			sum, err = hashOf(full)
		}
		if sum != r.SHA {
			if gone := c.MediaGuard.Check(c.Media); gone != nil {
				return rep, gone
			}
			rep.Failed = append(rep.Failed, fmt.Sprintf("%s: placed file missing or different (%v)", r.Rel, err))
			continue
		}
		chosen[k] = true
		taken++
		if !c.Apply {
			rep.Pending = append(rep.Pending, r.Rel)
			continue
		}
		batch = append(batch, r)
		if len(batch) >= registerBatch {
			if err := flush(); err != nil {
				return rep, err
			}
		}
	}
	return rep, flush()
}
