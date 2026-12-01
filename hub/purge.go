package hub

// Permanent removal of what is in the gallery's Trash. The hub keeps the record,
// and the record comes first: from the moment a content is in it, the hub refuses
// to take it in again and tells phones not to upload it. It stays after the erase.
//
// The order, per content:
//
//	1. recorded (the gallery has checked it and locked it against Restore);
//	2. the hub rereads the gallery disk's copy. Once that matches, the phone that
//	   asked may delete its own copy at once: a good copy stays for the wait;
//	3. for -purge-grace (7 days) nothing on any server disk is touched, and the
//	   removal can be cancelled (app, or `revert` on the owner-only socket);
//	4. then it is published: the hub drops its own inbox copies and writes the disk
//	   jobs file; each disk's job (replica/purge_exec.py, run by hand) erases;
//	5. when the inbox and every disk with a results file are done, other phones may
//	   delete their copies too, each only after confirming there;
//	6. the gallery forgets the Trash entry once its inventory lists nothing.
//
// The hub itself erases nothing on any disk but its own inbox. Disks listed in
// -purge-waiting have no job: they are shown as waiting and may still hold copies.
//
// New removals need -purge-users. The block works whether or not that is set.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	purgeAtOnce  = 20
	purgeEvery   = 10 * time.Second
	upRemoved    = "removed" // erased from the backups on purpose: do not send it
	stateRemoved = "removed"
	inboxDisk    = "inbox"
)

const purgeSchema = `
CREATE TABLE IF NOT EXISTS purge (sha256 TEXT PRIMARY KEY, size INTEGER NOT NULL, name TEXT NOT NULL, video INTEGER NOT NULL,
	paths TEXT NOT NULL, device TEXT NOT NULL, at INTEGER NOT NULL, publish_at INTEGER NOT NULL,
	published INTEGER NOT NULL DEFAULT 0, forgotten INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS step (sha256 TEXT NOT NULL, disk TEXT NOT NULL, state TEXT NOT NULL, detail TEXT NOT NULL,
	at INTEGER NOT NULL, PRIMARY KEY (sha256, disk));
CREATE TABLE IF NOT EXISTS phone (sha256 TEXT NOT NULL, device TEXT NOT NULL, at INTEGER NOT NULL, PRIMARY KEY (sha256, device));
CREATE TABLE IF NOT EXISTS history (id INTEGER PRIMARY KEY AUTOINCREMENT, sha256 TEXT NOT NULL, what TEXT NOT NULL,
	who TEXT NOT NULL, at INTEGER NOT NULL);`

type PurgeConfig struct {
	Users   []string          // the accounts that may start or cancel; none = nobody
	Jobs    string            // the jobs file the disk jobs read
	Results map[string]string // disk name to its results file; every one must report done
	Waiting []string          // disks without a job
	Grace   time.Duration
}

type Purger struct {
	db     *sql.DB
	failed map[string]string // why a gallery copy was last not confirmed, to log changes only
	cfg    PurgeConfig
	now    func() time.Time
	mu     sync.Mutex // one change or step at a time
}

type purgeRow struct {
	SHA, Name, Device           string
	Size, At, PublishAt         int64
	Video, Published, Forgotten bool
	GalleryOK                   bool // the gallery disk's copy was reread and matched, after the record
	Paths                       []string
}

type purgeJob struct {
	SHA   string   `json:"sha256"`
	Size  int64    `json:"size"`
	Paths []string `json:"paths"` // where the gallery lists it; a disk with its own inventory uses that instead
}

type purgeJobs struct {
	Version int        `json:"version"`
	At      int64      `json:"createdAt"`
	Jobs    []purgeJob `json:"jobs"`
}

type diskResult struct {
	SHA    string `json:"sha256"`
	State  string `json:"state"` // done, problem
	Detail string `json:"detail"`
}

type diskResults struct {
	Version int          `json:"version"`
	Disk    string       `json:"disk"`
	Results []diskResult `json:"results"`
}

func OpenPurger(path string, cfg PurgeConfig) (*Purger, error) {
	u, err := sqliteURL(path, "mode=rwc&_pragma=busy_timeout(10000)&_pragma=synchronous(FULL)")
	if err != nil {
		return nil, err
	}
	db, err := sql.Open("sqlite", u)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(purgeSchema); err != nil {
		db.Close()
		return nil, err
	}
	// records made before this column keep working; they start as not checked
	var has int
	err = db.QueryRow("SELECT COUNT(*) FROM pragma_table_info('purge') WHERE name = 'gallery_ok'").Scan(&has)
	if err == nil && has == 0 {
		_, err = db.Exec("ALTER TABLE purge ADD COLUMN gallery_ok INTEGER NOT NULL DEFAULT 0")
	}
	if err != nil {
		db.Close()
		return nil, err
	}
	return &Purger{db: db, cfg: cfg, now: time.Now}, nil
}

var diskNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// parsePurge checks the flags: without all of what a removal needs, none can start.
func parsePurge(users, jobs, results, waiting string, grace time.Duration) (PurgeConfig, error) {
	c := PurgeConfig{Jobs: jobs, Results: map[string]string{}, Grace: grace}
	for _, u := range strings.Split(users, ",") {
		if u = strings.TrimSpace(u); u != "" {
			if !accountRe.MatchString(u) {
				return c, errors.New("-purge-users is account,account")
			}
			c.Users = append(c.Users, u)
		}
	}
	for _, part := range strings.Split(results, ",") {
		if part = strings.TrimSpace(part); part == "" {
			continue
		}
		name, file, ok := strings.Cut(part, "=")
		if !ok || !diskNameRe.MatchString(name) || name == inboxDisk || !filepath.IsAbs(file) || c.Results[name] != "" {
			return c, errors.New("-purge-results is disk=/FILE,...")
		}
		c.Results[name] = file
	}
	for _, name := range strings.Split(waiting, ",") {
		if name = strings.TrimSpace(name); name != "" {
			if !diskNameRe.MatchString(name) || c.Results[name] != "" {
				return c, errors.New("-purge-waiting names disks that have no results file")
			}
			c.Waiting = append(c.Waiting, name)
		}
	}
	if users != "" && (len(c.Users) == 0 || !filepath.IsAbs(jobs) || len(c.Results) == 0 || grace < 0) {
		return c, errors.New("-purge-users needs -purge-jobs /FILE and -purge-results")
	}
	return c, nil
}

func (p *Purger) enabled() bool { return len(p.cfg.Users) > 0 }

func (p *Purger) mayDelete(account string) bool {
	for _, u := range p.cfg.Users {
		if u == account {
			return true
		}
	}
	return false
}

// Blocked is true for every content in the record, whatever its progress.
func (p *Purger) Blocked(ctx context.Context, sha string) (bool, error) {
	var n int
	err := p.db.QueryRowContext(ctx, "SELECT COUNT(*) FROM purge WHERE sha256 = ?", sha).Scan(&n)
	return n > 0, err
}

func (p *Purger) rows(ctx context.Context) ([]purgeRow, error) {
	rows, err := p.db.QueryContext(ctx, `SELECT sha256, size, name, video, paths, device, at, publish_at, published, forgotten, gallery_ok
		FROM purge ORDER BY at DESC, sha256 LIMIT 5000`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []purgeRow
	for rows.Next() {
		var r purgeRow
		var paths string
		if err := rows.Scan(&r.SHA, &r.Size, &r.Name, &r.Video, &paths, &r.Device, &r.At, &r.PublishAt, &r.Published, &r.Forgotten, &r.GalleryOK); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(paths), &r.Paths); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (p *Purger) steps(ctx context.Context) (map[string]map[string]diskResult, error) {
	rows, err := p.db.QueryContext(ctx, "SELECT sha256, disk, state, detail FROM step")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]diskResult{}
	for rows.Next() {
		var sha, disk string
		var r diskResult
		if err := rows.Scan(&sha, &disk, &r.State, &r.Detail); err != nil {
			return nil, err
		}
		if out[sha] == nil {
			out[sha] = map[string]diskResult{}
		}
		out[sha][disk] = r
	}
	return out, rows.Err()
}

// required are the places that must be done before a phone may delete.
func (p *Purger) required() []string {
	out := []string{}
	for d := range p.cfg.Results {
		out = append(out, d)
	}
	sort.Strings(out)
	return append([]string{inboxDisk}, out...)
}

// ready: published, and every required place done. With no disk configured, never.
func (p *Purger) ready(r purgeRow, steps map[string]diskResult) bool {
	if !r.Published || len(p.cfg.Results) == 0 {
		return false
	}
	for _, d := range p.required() {
		if steps[d].State != "done" {
			return false
		}
	}
	return true
}

// setStep records progress. "done" is never taken back.
func (p *Purger) setStep(ctx context.Context, sha, disk, state, detail string) error {
	res, err := p.db.ExecContext(ctx, `INSERT INTO step VALUES (?,?,?,?,?) ON CONFLICT (sha256, disk) DO UPDATE
		SET state = excluded.state, detail = excluded.detail, at = excluded.at
		WHERE step.state <> 'done' AND (step.state <> excluded.state OR step.detail <> excluded.detail)`,
		sha, disk, state, detail, p.now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("removal %.12s: %s %s %s", sha, disk, state, detail)
		_, err = p.db.ExecContext(ctx, "INSERT INTO history (sha256, what, who, at) VALUES (?,?,?,?)", sha, state+" "+detail, disk, p.now().Unix())
	}
	return err
}

// galleryPost asks the gallery on the app socket, as the given account.
func (h *Hub) galleryPost(ctx context.Context, path, account string, body, into any) (int, string, error) {
	if h.gallery == nil {
		return 0, "", errors.New("no gallery socket")
	}
	b, err := json.Marshal(body)
	if err != nil {
		return 0, "", err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://gallery"+path, bytes.NewReader(b))
	if err != nil {
		return 0, "", err
	}
	r.Header.Set("X-Account", account)
	r.Header.Set("Content-Type", "application/json")
	res, err := h.gallery.Do(r)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	reply, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return 0, "", err
	}
	if res.StatusCode != 200 {
		var e struct {
			Error struct{ Message string } `json:"error"`
		}
		json.Unmarshal(reply, &e)
		return res.StatusCode, e.Error.Message, fmt.Errorf("the gallery answered %d", res.StatusCode)
	}
	return 200, "", json.Unmarshal(reply, into)
}

type refusal struct {
	code int
	msg  string
}

func (r refusal) Error() string { return r.msg }

type heldContent struct {
	SHA   string   `json:"sha"`
	Size  int64    `json:"size"`
	Name  string   `json:"name"`
	Video bool     `json:"video"`
	Paths []string `json:"paths"`
}

// StartRemoval records contents for removal, all of them or none.
func (h *Hub) StartRemoval(ctx context.Context, device, account string, shas []string) error {
	p := h.purge
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx = context.WithoutCancel(ctx) // a phone that hangs up must not leave half of it
	var fresh []string
	for _, s := range shas {
		blocked, err := p.Blocked(ctx, s)
		if err != nil {
			return err
		}
		if !blocked {
			fresh = append(fresh, s)
		}
	}
	if len(fresh) == 0 {
		return nil // asked twice
	}
	var held struct{ Items []heldContent }
	code, msg, err := h.galleryPost(ctx, "/app/hold", account, map[string]any{"shas": fresh}, &held)
	if code == 409 {
		return refusal{409, msg}
	}
	if err != nil {
		return refusal{502, "the gallery cannot be reached"}
	}
	record := func() error {
		if len(held.Items) != len(fresh) {
			return errors.New("the gallery answered for other contents")
		}
		if h.uploader != nil { // no upload may be finishing while the block appears
			h.uploader.publish.Lock()
			defer h.uploader.publish.Unlock()
		}
		tx, err := p.db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		now := p.now()
		asked := map[string]bool{}
		for _, s := range fresh {
			asked[s] = true
		}
		for _, c := range held.Items {
			if !asked[c.SHA] || c.Size <= 0 || len(c.Paths) == 0 {
				return errors.New("the gallery answered for other contents")
			}
			delete(asked, c.SHA)
			paths, err := json.Marshal(c.Paths)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO purge (sha256, size, name, video, paths, device, at, publish_at) VALUES (?,?,?,?,?,?,?,?)",
				c.SHA, c.Size, c.Name, c.Video, string(paths), device, now.Unix(), now.Add(p.cfg.Grace).Unix()); err != nil {
				return err
			}
			if _, err := tx.Exec("INSERT INTO history (sha256, what, who, at) VALUES (?,'asked',?,?)", c.SHA, device, now.Unix()); err != nil {
				return err
			}
		}
		return tx.Commit()
	}
	if err := record(); err != nil {
		var ok struct{}
		h.galleryPost(ctx, "/app/release", account, map[string]any{"shas": fresh}, &ok) // nothing was recorded: unlock
		return err
	}
	log.Printf("%s: removal asked for %d item(s)", device, len(fresh))
	return nil
}

// CancelRemoval undoes a record while nothing on the servers can have been erased
// yet. restore also takes the items out of Trash. A phone that already deleted its
// copy does not get it back.
func (h *Hub) CancelRemoval(ctx context.Context, device, account string, shas []string, restore bool) error {
	p := h.purge
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx = context.WithoutCancel(ctx)
	tx, err := p.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, s := range shas {
		res, err := tx.Exec("DELETE FROM purge WHERE sha256 = ? AND published = 0", s)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return refusal{409, "too late to cancel: erasing may have started"}
		}
		if _, err := tx.Exec("INSERT INTO history (sha256, what, who, at) VALUES (?,'cancelled',?,?)", s, device, p.now().Unix()); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// if this fails the items stay locked in Trash: nothing is lost, and asking to cancel is not needed again
	var ok struct{}
	if _, _, err := h.galleryPost(ctx, "/app/release", account, map[string]any{"shas": shas, "restore": restore}, &ok); err != nil {
		log.Printf("removal cancelled, but the gallery did not unlock: %v", err)
		if restore {
			return refusal{502, "cancelled, but the gallery could not restore it: restore it from Trash in the app"}
		}
	}
	return nil
}

// dropInbox erases the hub's own copies of a content, each only after rehashing it.
func (u *Uploader) dropInbox(ctx context.Context, k content) (state, detail string, err error) {
	u.publish.Lock()
	defer u.publish.Unlock()
	if err := u.ready(); err != nil {
		return "", "", err
	}
	rows, err := u.rowsFor(ctx, "WHERE sha256 = ?", k.SHA256)
	if err != nil {
		return "", "", err
	}
	for _, r := range rows {
		full := filepath.Join(u.library, r.Rel)
		info, err := os.Lstat(full)
		if err == nil {
			sum := ""
			if info.Mode().IsRegular() && info.Size() == k.Size {
				if sum, err = hashOf(full); err != nil {
					return "", "", err
				}
			}
			if sum != k.SHA256 {
				return "problem", "an inbox file does not match: " + r.Rel, nil
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", "", err
		}
		if err := u.forget(ctx, r, "removed from the backups on request"); err != nil {
			return "", "", err
		}
	}
	return "done", "", nil
}

// writeJobs lists what is published and not yet finished everywhere.
func (p *Purger) writeJobs(rows []purgeRow, steps map[string]map[string]diskResult) error {
	out := purgeJobs{Version: 1, At: p.now().Unix(), Jobs: []purgeJob{}}
	for _, r := range rows {
		if r.Published && !p.ready(r, steps[r.SHA]) {
			out.Jobs = append(out.Jobs, purgeJob{r.SHA, r.Size, r.Paths})
		}
	}
	return writeJSON(p.cfg.Jobs, out, 0o644)
}

func readResults(path, disk string) ([]diskResult, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var in diskResults
	if err := json.NewDecoder(io.LimitReader(f, 4<<20)).Decode(&in); err != nil {
		return nil, err
	}
	if in.Version != 1 || in.Disk != disk {
		return nil, fmt.Errorf("these are not the results of %s", disk)
	}
	return in.Results, nil
}

// checkGalleryCopies rereads, from the disk, the gallery's copy of what was just
// recorded. Only then may the phone that asked delete its own.
func (h *Hub) checkGalleryCopies(ctx context.Context) error {
	p := h.purge
	rows, err := p.rows(ctx)
	if err != nil {
		return err
	}
	for _, r := range rows {
		if r.GalleryOK || r.Published || h.checker == nil {
			continue
		}
		status, detail := h.checker.checkGallery(ctx, content{r.SHA, r.Size}, true)
		if status != checkFound {
			if p.failed == nil {
				p.failed = map[string]string{}
			}
			if p.failed[r.SHA] != detail {
				log.Printf("removal %.12s: gallery copy not confirmed, the phone keeps its own: %s", r.SHA, detail)
				p.failed[r.SHA] = detail
			}
			continue
		}
		if _, err := p.db.ExecContext(ctx, "UPDATE purge SET gallery_ok = 1 WHERE sha256 = ?", r.SHA); err != nil {
			return err
		}
		log.Printf("removal %.12s: gallery copy reread and matches", r.SHA)
	}
	return nil
}

// PurgeStep moves every removal on as far as it can go now.
func (h *Hub) PurgeStep(ctx context.Context) error {
	p := h.purge
	if p == nil || !p.enabled() { // switched off: nothing is published or erased; the block stays
		return nil
	}
	// outside the lock: rereading a large video takes a while. Only RunPurge calls this.
	checked := h.checkGalleryCopies(ctx)
	p.mu.Lock()
	defer p.mu.Unlock()
	res, err := p.db.ExecContext(ctx, "UPDATE purge SET published = 1 WHERE published = 0 AND publish_at <= ?", p.now().Unix())
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		log.Printf("removal: %d item(s) can no longer be cancelled", n)
	}
	rows, err := p.rows(ctx)
	if err != nil {
		return err
	}
	steps, err := p.steps(ctx)
	if err != nil {
		return err
	}
	published := map[string]bool{}
	var problems []error
	if checked != nil {
		problems = append(problems, checked)
	}
	for _, r := range rows {
		if !r.Published {
			continue
		}
		published[r.SHA] = true
		if steps[r.SHA][inboxDisk].State == "done" {
			continue
		}
		state, detail := "done", "uploads are off: no inbox"
		if h.uploader != nil {
			if state, detail, err = h.uploader.dropInbox(ctx, content{r.SHA, r.Size}); err != nil {
				problems = append(problems, err)
				continue
			}
		}
		if err := p.setStep(ctx, r.SHA, inboxDisk, state, detail); err != nil {
			return err
		}
	}
	for disk, file := range p.cfg.Results {
		results, err := readResults(file, disk)
		if err != nil {
			problems = append(problems, fmt.Errorf("%s results: %w", disk, err))
			continue
		}
		for _, d := range results {
			// only for what this hub published: a results file cannot invent progress
			if published[d.SHA] && (d.State == "done" || d.State == "problem") && len(d.Detail) <= 300 {
				if err := p.setStep(ctx, d.SHA, disk, d.State, d.Detail); err != nil {
					return err
				}
			}
		}
	}
	if steps, err = p.steps(ctx); err != nil {
		return err
	}
	if err := p.writeJobs(rows, steps); err != nil {
		problems = append(problems, fmt.Errorf("jobs file: %w", err))
	}
	var ask []string
	for _, r := range rows {
		if !r.Forgotten && p.ready(r, steps[r.SHA]) && len(ask) < 500 {
			ask = append(ask, r.SHA)
		}
	}
	if len(ask) > 0 {
		var out struct{ Gone []string }
		if _, _, err := h.galleryPost(ctx, "/app/finished", p.cfg.Users[0], map[string]any{"shas": ask}, &out); err != nil {
			problems = append(problems, err)
		}
		for _, s := range out.Gone {
			if _, err := p.db.ExecContext(ctx, "UPDATE purge SET forgotten = 1 WHERE sha256 = ?", s); err != nil {
				return err
			}
		}
	}
	return errors.Join(problems...)
}

func (h *Hub) RunPurge(ctx context.Context) {
	last := ""
	for {
		why := ""
		if err := h.PurgeStep(ctx); err != nil {
			why = err.Error()
		}
		if why != last && why != "" {
			log.Printf("removal: %s", why)
		}
		last = why
		select {
		case <-ctx.Done():
			return
		case <-time.After(purgeEvery):
		}
	}
}

type purgeDisk struct {
	Disk   string `json:"disk"`
	State  string `json:"state"` // waiting, done, problem, not covered
	Detail string `json:"detail"`
}

type purgeItem struct {
	SHA         string      `json:"sha"`
	Size        int64       `json:"size"`
	Name        string      `json:"name"`
	Video       bool        `json:"video"`
	At          int64       `json:"at"`
	Cancellable bool        `json:"cancellable"`
	PublishAt   int64       `json:"publishAt"`
	Disks       []purgeDisk `json:"disks"`
	PhoneReady  bool        `json:"phoneReady"` // THIS phone may delete its copy
	GalleryOK   bool        `json:"galleryOk"`  // the gallery disk's copy was confirmed after the record
	PhoneDone   bool        `json:"phoneDone"`  // this phone said it deleted its copy
}

func (p *Purger) list(ctx context.Context, device string) ([]purgeItem, error) {
	rows, err := p.rows(ctx)
	if err != nil {
		return nil, err
	}
	steps, err := p.steps(ctx)
	if err != nil {
		return nil, err
	}
	mine := map[string]bool{}
	done, err := p.db.QueryContext(ctx, "SELECT sha256 FROM phone WHERE device = ?", device)
	if err != nil {
		return nil, err
	}
	defer done.Close()
	for done.Next() {
		var s string
		if err := done.Scan(&s); err != nil {
			return nil, err
		}
		mine[s] = true
	}
	out := []purgeItem{}
	for _, r := range rows {
		it := purgeItem{SHA: r.SHA, Size: r.Size, Name: r.Name, Video: r.Video, At: r.At, Cancellable: !r.Published,
			PublishAt: r.PublishAt, GalleryOK: r.GalleryOK, PhoneDone: mine[r.SHA],
			// the phone that asked: as soon as a good copy is known to stay for the wait.
			// Any other phone: once the disks are done, and after confirming there
			PhoneReady: p.ready(r, steps[r.SHA]) || (p.enabled() && r.GalleryOK && r.Device == device)}
		for _, d := range p.required() {
			s := steps[r.SHA][d]
			if s.State == "" {
				s.State = "waiting"
			}
			it.Disks = append(it.Disks, purgeDisk{d, s.State, s.Detail})
		}
		for _, d := range p.cfg.Waiting {
			it.Disks = append(it.Disks, purgeDisk{d, "not covered", "not connected: it may still hold a copy"})
		}
		out = append(out, it)
	}
	return out, done.Err()
}

// servePurge: GET /v1/purge; POST /v1/purge {"shas":[...],"confirm":"delete"},
// /v1/purge/cancel {"shas":[...]} and /v1/purge/phone {"shas":[...]}.
func (h *Hub) servePurge(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	device, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	p := h.purge
	if p == nil {
		http.NotFound(w, r)
		return
	}
	if !h.allow(device) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	account := deviceAccount(device)
	admin := p.mayDelete(account)
	reply := func(v any) {
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		json.NewEncoder(w).Encode(v)
	}
	fail := func(err error) {
		var no refusal
		if errors.As(err, &no) {
			http.Error(w, no.msg, no.code)
			return
		}
		log.Printf("%s: removal: %v", device, err)
		http.Error(w, "the server could not do that", http.StatusInternalServerError)
	}
	action := r.PathValue("action")
	if r.Method == http.MethodGet {
		if action != "" {
			http.NotFound(w, r)
			return
		}
		items, err := p.list(r.Context(), device)
		if err != nil {
			fail(err)
			return
		}
		reply(map[string]any{"enabled": p.enabled(), "canDelete": admin, "graceSeconds": int64(p.cfg.Grace / time.Second), "disks": p.required(), "waiting": append([]string{}, p.cfg.Waiting...), "items": items})
		return
	}
	var in struct {
		SHAs    []string `json:"shas"`
		Confirm string   `json:"confirm"`
	}
	most := purgeAtOnce
	if action == "phone" {
		most = 500
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in); err != nil || len(in.SHAs) == 0 || len(in.SHAs) > most {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	seen := map[string]bool{}
	for _, s := range in.SHAs {
		if !shaRe.MatchString(s) || seen[s] {
			http.Error(w, "bad content", http.StatusBadRequest)
			return
		}
		seen[s] = true
	}
	switch action {
	case "phone":
		items, err := p.list(r.Context(), device)
		if err != nil {
			fail(err)
			return
		}
		for _, it := range items {
			if seen[it.SHA] && it.PhoneReady {
				if _, err := p.db.ExecContext(r.Context(), "INSERT OR IGNORE INTO phone VALUES (?,?,?)", it.SHA, device, p.now().Unix()); err != nil {
					fail(err)
					return
				}
				log.Printf("%s: removal %.12s: deleted from this phone", device, it.SHA)
			}
		}
	case "", "cancel":
		if !admin {
			http.Error(w, "this account can't do this", http.StatusForbidden)
			return
		}
		var err error
		if action == "cancel" {
			err = h.CancelRemoval(r.Context(), device, account, in.SHAs, false)
		} else if in.Confirm != "delete" {
			err = refusal{400, "not confirmed"}
		} else {
			err = h.StartRemoval(r.Context(), device, account, in.SHAs)
		}
		if err != nil {
			fail(err)
			return
		}
	default:
		http.NotFound(w, r)
		return
	}
	reply(map[string]bool{"ok": true})
}

// queued is one removal, for whoever looks after the backups.
type queued struct {
	SHA        string   `json:"sha256"`
	Name       string   `json:"name"`
	Size       int64    `json:"size"`
	AskedBy    string   `json:"askedBy"`
	AskedAt    string   `json:"askedAt"`
	ErasableAt string   `json:"erasableFrom"` // when the disk jobs get it
	State      string   `json:"state"`        // waiting (can be reverted), due, erased
	GalleryOK  bool     `json:"galleryCopyConfirmed"`
	Disks      []string `json:"disks"`
	Phones     []string `json:"deletedFromPhones"`
}

// Queue lists every removal, newest first.
func (p *Purger) Queue(ctx context.Context) ([]queued, error) {
	rows, err := p.rows(ctx)
	if err != nil {
		return nil, err
	}
	steps, err := p.steps(ctx)
	if err != nil {
		return nil, err
	}
	phones := map[string][]string{}
	res, err := p.db.QueryContext(ctx, "SELECT sha256, device FROM phone ORDER BY device")
	if err != nil {
		return nil, err
	}
	defer res.Close()
	for res.Next() {
		var s, d string
		if err := res.Scan(&s, &d); err != nil {
			return nil, err
		}
		phones[s] = append(phones[s], d)
	}
	stamp := func(t int64) string { return time.Unix(t, 0).UTC().Format("2006-01-02 15:04 UTC") }
	out := []queued{}
	for _, r := range rows {
		q := queued{SHA: r.SHA, Name: r.Name, Size: r.Size, AskedBy: r.Device, AskedAt: stamp(r.At), ErasableAt: stamp(r.PublishAt),
			State: "waiting", GalleryOK: r.GalleryOK, Disks: []string{}, Phones: append([]string{}, phones[r.SHA]...)}
		if r.Published {
			q.State = "due"
		}
		if p.ready(r, steps[r.SHA]) {
			q.State = "erased"
		}
		for _, d := range p.required() {
			state := steps[r.SHA][d].State
			if state == "" {
				state = "not done"
			}
			q.Disks = append(q.Disks, d+": "+state)
		}
		out = append(out, q)
	}
	return out, res.Err()
}

// Revert cancels one waiting removal and restores it from Trash. sha may be the
// first 12 or more characters, if only one removal begins with them.
func (h *Hub) Revert(ctx context.Context, sha string) (string, error) {
	p := h.purge
	if p == nil || !p.enabled() {
		return "", errors.New("permanent removal is not enabled")
	}
	rows, err := p.rows(ctx)
	if err != nil {
		return "", err
	}
	var found []purgeRow
	for _, r := range rows {
		if len(sha) >= 12 && strings.HasPrefix(r.SHA, sha) {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%d removals begin with %q (give at least 12 characters)", len(found), sha)
	}
	if err := h.CancelRemoval(ctx, "agent", p.cfg.Users[0], []string{found[0].SHA}, true); err != nil {
		return "", err
	}
	return found[0].Name, nil
}
