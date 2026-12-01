package hub

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// RefreshSnapshot is Snapshot for a timer: it does nothing while the source is
// unchanged, and refuses to run a nearly full disk out of space.
func RefreshSnapshot(from, to string, keepFree int64) (bool, error) {
	src, err := os.Stat(from)
	if err != nil {
		return false, err
	}
	_, journal := os.Stat(from + "-journal")
	// a snapshot carries the modification time its source had before it was copied
	if dst, err := os.Stat(to); err == nil && dst.ModTime().Equal(src.ModTime()) && errors.Is(journal, fs.ErrNotExist) {
		return false, nil
	}
	free, err := freeBytes(filepath.Dir(to))
	if err != nil {
		return false, err
	}
	if free-src.Size() < keepFree {
		return false, fmt.Errorf("not enough space for a snapshot: %d MB free, need %d MB", free>>20, (src.Size()+keepFree)>>20)
	}
	if err := Snapshot(from, to); err != nil {
		return false, err
	}
	// a write during the copy leaves the source newer, so the next run copies again
	return true, os.Chtimes(to, src.ModTime(), src.ModTime())
}

// Snapshot writes a consistent copy of a database and renames it into place, so
// that the hub never reads the live file.
func Snapshot(from, to string) error {
	db, err := openSQLite(from, "mode=rw&_pragma=busy_timeout(30000)")
	if err != nil {
		return err
	}
	defer db.Close()
	tmp := to + ".tmp-" + randomHex(6)
	defer os.Remove(tmp)
	if _, err := db.Exec("VACUUM INTO ?", tmp); err != nil {
		return err
	}
	f, err := os.Open(tmp)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Chmod(0o644), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	return syncDir(filepath.Dir(to))
}
