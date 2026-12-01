package hub

// place runs on the machine that holds the disk (the disk host), never in a container. It
// copies finished uploads from the inbox, which containers can write, into the
// gallery media, which they cannot. It adds files and never changes or removes one.
// It never opens a database.
//
// Everything in the inbox is hostile input. Files are copied, never hard-linked: a
// link would leave a container able to change the gallery file through the inbox.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
)

type PlaceConfig struct {
	Base, Inbox string // the inbox is Base/Inbox; no part of Inbox may be a link
	Media       string // gallery media root
	State       string // on this machine's own disk: lock and daily totals
	InboxGuard  Guard
	MediaGuard  Guard
	Labels      []string // the only top folders it may add to
	MaxFile     int64
	DailyBytes  int64
	DailyFiles  int
	MinFree     int64
	Apply       bool

	anyLabel bool                                        // single-machine import: no label list
	blocked  func(context.Context, string) (bool, error) // nil, or: recorded for removal?

	now   func() time.Time
	crash func(step string) error // tests: stop here
}

type PlaceReport struct {
	Applied bool     `json:"applied"`
	Placed  []string `json:"placed,omitempty"`
	Pending []string `json:"pending,omitempty"` // dry run
	Already int      `json:"alreadyPlaced"`
	Refused []string `json:"refused,omitempty"`
	Waiting string   `json:"waiting,omitempty"` // a daily or space limit stopped the run
}

type budget struct {
	Day   string `json:"day"`
	Bytes int64  `json:"bytes"`
	Files int    `json:"files"`
}

func (c *PlaceConfig) storage() error {
	inbox := filepath.Join(c.Base, c.Inbox)
	if err := c.InboxGuard.Check(inbox, filepath.Join(inbox, "library"), filepath.Join(inbox, "outbox")); err != nil {
		return err
	}
	return c.MediaGuard.Check(c.Media)
}

func (c *PlaceConfig) step(s string) error {
	if c.crash != nil {
		return c.crash(s)
	}
	return nil
}

func Place(ctx context.Context, c PlaceConfig) (rep PlaceReport, err error) {
	rep.Applied = c.Apply
	if len(c.Labels) == 0 && !c.anyLabel {
		return rep, errors.New("no allowed labels")
	}
	for _, l := range c.Labels {
		if !nsRe.MatchString(l) {
			return rep, fmt.Errorf("bad label %q", l)
		}
	}
	if c.MaxFile <= 0 || c.DailyBytes <= 0 || c.DailyFiles <= 0 {
		return rep, errors.New("limits must be positive")
	}
	if c.now == nil {
		c.now = time.Now
	}
	if err := c.storage(); err != nil {
		return rep, err
	}
	if c.Apply {
		if err := os.MkdirAll(c.State, 0o700); err != nil {
			return rep, err
		}
		unlock, err := lockFile(filepath.Join(c.State, "lock"))
		if err != nil {
			return rep, err
		}
		defer unlock()
		if err := ensureDirs(c.Media, receiptDir); err != nil {
			return rep, err
		}
		clearTemps(filepath.Join(c.Media, receiptDir), ".tmp-*")
	}
	outbox, err := openBeneath(c.Base, path.Join(c.Inbox, "outbox"), true)
	if err != nil {
		return rep, fmt.Errorf("outbox: %w", err)
	}
	names, err := listJSON(outbox)
	outbox.Close()
	if err != nil {
		return rep, fmt.Errorf("outbox: %w", err)
	}
	sort.Strings(names)
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return rep, err
		}
		if err := c.storage(); err != nil { // it can vanish between two files
			return rep, err
		}
		r, err := c.manifest(name)
		if err == nil {
			err = c.one(ctx, r, &rep)
		}
		var stop limitReached
		switch {
		case errors.As(err, &stop):
			rep.Waiting = stop.Error()
			return rep, nil
		case err != nil:
			// a failure because the disk went away is not the file's fault
			if gone := c.storage(); gone != nil {
				return rep, gone
			}
			if c.crash != nil || errors.Is(err, syscall.ENOSPC) {
				return rep, err
			}
			rep.Refused = append(rep.Refused, fmt.Sprintf("%.80q: %v", name, err))
		}
	}
	return rep, nil
}

func (c *PlaceConfig) manifest(name string) (row, error) {
	var r row
	b, err := readBeneath(c.Base, path.Join(c.Inbox, "outbox", name), maxManifest)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(b, &r); err != nil {
		return r, errors.New("not a manifest")
	}
	if err := checkRow(r); err != nil {
		return r, err
	}
	if r.id() != name {
		return r, errors.New("manifest name does not match its content")
	}
	if label, _, _ := strings.Cut(r.Rel, "/"); !c.anyLabel && !slices.Contains(c.Labels, label) {
		return r, fmt.Errorf("label %q is not allowed", label)
	}
	if r.Size > c.MaxFile {
		return r, errors.New("larger than the file limit")
	}
	return r, nil
}

type limitReached string

func (l limitReached) Error() string { return string(l) }

func clearTemps(dir, pattern string) {
	old, _ := filepath.Glob(filepath.Join(dir, pattern))
	for _, f := range old {
		os.Remove(f)
	}
}

// spend reserves the day's allowance before copying, so that neither a crash nor a
// failing file can be used to get past it.
func (c *PlaceConfig) spend(size int64) error {
	p := filepath.Join(c.State, "budget.json")
	var b budget
	raw, err := os.ReadFile(p)
	if err == nil {
		err = json.Unmarshal(raw, &b)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("daily totals: %w", err)
	}
	if day := c.now().UTC().Format("2006-01-02"); b.Day != day {
		b = budget{Day: day}
	}
	if b.Files+1 > c.DailyFiles || b.Bytes+size > c.DailyBytes {
		return limitReached("daily limit reached")
	}
	b.Files, b.Bytes = b.Files+1, b.Bytes+size
	return writeJSON(p, b, 0o600)
}

func (c *PlaceConfig) isBlocked(ctx context.Context, sha string) (bool, error) {
	if c.blocked == nil {
		return false, nil
	}
	return c.blocked(ctx, sha)
}

func (c *PlaceConfig) one(ctx context.Context, r row, rep *PlaceReport) error {
	if gone, err := c.isBlocked(ctx, r.SHA); err != nil || gone {
		return err
	}
	receipt := filepath.Join(c.Media, receiptDir, r.id())
	if raw, err := os.ReadFile(receipt); err == nil {
		var done row
		if json.Unmarshal(raw, &done) == nil && checkRow(done) == nil {
			if _, st, err := statIn(c.Media, done.Rel); err == nil && st.Size() == r.Size {
				rep.Already++
				return nil
			}
		}
	}
	if !c.Apply {
		rep.Pending = append(rep.Pending, r.Rel)
		return nil
	}
	src, err := openBeneath(c.Base, path.Join(c.Inbox, "library", r.Rel), false)
	if err != nil {
		return err
	}
	defer src.Close()
	if st, err := src.Stat(); err != nil || st.Size() != r.Size {
		return fmt.Errorf("size differs from the manifest (%v)", err)
	}

	dir := path.Dir(r.Rel)
	if err := ensureDirs(c.Media, path.Dir(dir), dir); err != nil {
		return err
	}
	full := filepath.Join(c.Media, dir)
	clearTemps(full, ".place-*") // of a killed run; the lock means none is in use
	// A run killed after placing but before the receipt left the file there: adopt it.
	dest, adopted, err := pickName(ctx, nil, c.Media, dir, path.Base(r.Rel), r.SHA, func(p string) bool {
		st, err := os.Lstat(p)
		if err != nil || !st.Mode().IsRegular() || st.Size() != r.Size {
			return false
		}
		sum, err := hashOf(p)
		return err == nil && sum == r.SHA
	})
	if err != nil {
		return err
	}
	if !adopted {
		free, err := freeBytes(full)
		if err != nil {
			return err
		}
		if free-r.Size < c.MinFree {
			return limitReached("not enough free space")
		}
		if err := c.spend(r.Size); err != nil {
			return err
		}
		tmp, err := os.CreateTemp(full, ".place-*")
		if err != nil {
			return err
		}
		defer os.Remove(tmp.Name())
		h := sha256.New()
		// one byte past the size: a file that grows while we read must not pass
		n, err := io.Copy(io.MultiWriter(tmp, h), &slowReader{ctx: ctx, r: io.LimitReader(src, r.Size+1), start: time.Now()})
		err = errors.Join(err, tmp.Chmod(0o644), tmp.Sync(), tmp.Close())
		if err != nil {
			return err
		}
		if n != r.Size || hex.EncodeToString(h.Sum(nil)) != r.SHA {
			return errors.New("content does not match the manifest")
		}
		if err := c.step("copied"); err != nil {
			return err
		}
		if err := c.storage(); err != nil {
			return err
		}
		if gone, err := c.isBlocked(ctx, r.SHA); err != nil || gone { // copying took a while
			return err
		}
		if err := os.Link(tmp.Name(), filepath.Join(c.Media, dest)); err != nil { // never overwrites
			return err
		}
	}
	final := filepath.Join(c.Media, dest)
	if r.Mtime > 0 {
		t := time.Unix(r.Mtime, 0)
		os.Chtimes(final, t, t) // cosmetic
	}
	if err := syncDir(full); err != nil {
		return err
	}
	if err := c.step("placed"); err != nil {
		return err
	}
	r.Rel = dest
	if err := writeJSON(receipt, r, 0o644); err != nil {
		return err
	}
	rep.Placed = append(rep.Placed, dest)
	return c.step("receipted")
}
