package hub

// Which gallery files a phone holds, so that a second disk can be given exactly
// those it lacks: most were in the gallery before any upload, so no placement
// receipt names them. Only content hashes and sizes are kept, as the phone asked
// about them: no names or paths from the phone.

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maxSeenPerDevice = 200_000 // a misbehaving device cannot fill the disk
	seenRefresh      = 12 * 3600
	maxPaths         = 3
)

type SeenFiles struct {
	db  *sql.DB
	now func() time.Time
}

func OpenSeen(path string) (*SeenFiles, error) {
	u, err := sqliteURL(path, "mode=rwc&_pragma=busy_timeout(5000)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	_, err = db.Exec(`CREATE TABLE IF NOT EXISTS seen (device TEXT NOT NULL, sha256 TEXT NOT NULL, size INTEGER NOT NULL,
		last_seen INTEGER NOT NULL, PRIMARY KEY (device, sha256, size))`)
	if err != nil {
		db.Close()
		return nil, err
	}
	return &SeenFiles{db: db, now: time.Now}, nil
}

// Record notes that the device holds these contents, all of which the gallery has.
// A row is rewritten at most twice a day, so repeated checks cost almost no writes.
func (s *SeenFiles) Record(ctx context.Context, device string, files []content) error {
	if len(files) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM seen WHERE device = ?", device).Scan(&n); err != nil {
		return err
	}
	now := s.now().Unix()
	for _, f := range files {
		update, err := tx.ExecContext(ctx, "UPDATE seen SET last_seen = CASE WHEN ? - last_seen >= ? THEN ? ELSE last_seen END WHERE device = ? AND sha256 = ? AND size = ?",
			now, seenRefresh, now, device, f.SHA256, f.Size)
		if err != nil {
			return err
		}
		if hit, _ := update.RowsAffected(); hit > 0 {
			continue
		}
		if n >= maxSeenPerDevice {
			return errors.New("too many files recorded for this device")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO seen VALUES (?,?,?,?)", device, f.SHA256, f.Size, now); err != nil {
			return err
		}
		n++
	}
	return tx.Commit()
}

// Recent returns what the device was seen holding since then.
func (s *SeenFiles) Recent(ctx context.Context, device string, since time.Time) ([]content, error) {
	rows, err := s.db.QueryContext(ctx, "SELECT sha256, size FROM seen WHERE device = ? AND last_seen >= ? ORDER BY sha256, size", device, since.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []content
	for rows.Next() {
		var c content
		if err := rows.Scan(&c.SHA256, &c.Size); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

type wantedFile struct {
	SHA256 string   `json:"sha256"`
	Size   int64    `json:"size"`
	Paths  []string `json:"paths"` // where the gallery has it, below the media root
}

// Wanted is what a device holds, the gallery has, and one replica's report lacks.
type Wanted struct {
	Device    string       `json:"device"`
	Replica   string       `json:"replica"`
	ReportAt  int64        `json:"reportAt"`
	Seen      int          `json:"seen"`         // gallery contents the device was seen holding
	OnReplica int          `json:"onReplica"`    // of those, proven by the report
	NotKept   int          `json:"notKeptThere"` // videos, for a replica that is not sent them
	NotListed int          `json:"notListed"`    // no longer in the gallery's inventory
	Bytes     int64        `json:"bytes"`        // of Files
	Files     []wantedFile `json:"files"`
}

// plainPath: usable as a line of the list and as a path below the media root.
func plainPath(p string) bool {
	if p == "" || strings.ContainsAny(p, "\t\n\r\x00") || strings.HasPrefix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || strings.HasPrefix(part, ".") {
			return false
		}
	}
	return true
}

func (h *Hub) wanted(ctx context.Context, device, replica string, since time.Time) (*Wanted, error) {
	if h.seen == nil || h.checker == nil {
		return nil, errors.New("the hub keeps no list: it has no inventory")
	}
	var report *replicaReport
	for _, r := range h.replicas {
		if r.name == replica {
			report = r
		}
	}
	if report == nil {
		return nil, fmt.Errorf("no replica called %q is configured", replica)
	}
	seen, err := h.seen.Recent(ctx, device, since)
	if err != nil {
		return nil, err
	}
	state := report.lookup(seen)
	if state.CheckedAt == 0 {
		// without a report everything would look missing: say so instead
		return nil, fmt.Errorf("there is no usable report of %q: what it lacks is not known", replica)
	}
	if err := h.checker.storage(); err != nil {
		return nil, err
	}
	out := &Wanted{Device: device, Replica: replica, ReportAt: state.CheckedAt, Seen: len(seen), Files: []wantedFile{}}
	gallery := h.checker.sources[:1] // never the hub's own inbox library
	for i, k := range seen {
		if h.purge != nil { // never ask for a copy of what is being removed
			if gone, err := h.purge.Blocked(ctx, k.SHA256); err != nil {
				return nil, err
			} else if gone {
				continue
			}
		}
		if state.VerifiedAt[i] > 0 {
			out.OnReplica++
			continue
		}
		found, err := locate(ctx, gallery, k)
		if err != nil {
			return nil, err
		}
		var paths []string
		for _, l := range found {
			if plainPath(l.rel) && len(paths) < maxPaths {
				paths = append(paths, l.rel)
			}
		}
		if len(paths) == 0 {
			out.NotListed++
			continue
		}
		if report.skipsVideoAt(paths[0]) {
			out.NotKept++
			continue
		}
		out.Bytes += k.Size
		out.Files = append(out.Files, wantedFile{k.SHA256, k.Size, paths})
	}
	return out, nil
}
