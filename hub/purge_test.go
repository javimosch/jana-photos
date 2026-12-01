package hub

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeGallery answers hold, release and finished like the real one, and notes what it was asked.
type fakeGallery struct {
	mu     sync.Mutex
	asked  []string
	items  map[string]heldContent
	gone   map[string]bool // the inventory no longer lists these
	refuse string
}

func (g *fakeGallery) serve(t *testing.T) *http.Client {
	dir, err := os.MkdirTemp("/tmp", "jbp")
	if err != nil {
		t.Fatal(err)
	}
	l, err := net.Listen("unix", filepath.Join(dir, "g"))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			SHAs    []string
			Restore bool
		}
		json.NewDecoder(r.Body).Decode(&in)
		g.mu.Lock()
		defer g.mu.Unlock()
		note := r.URL.Path + " " + r.Header.Get("X-Account")
		if in.Restore {
			note += " restore=true"
		}
		g.asked = append(g.asked, note)
		switch r.URL.Path {
		case "/app/hold":
			if g.refuse != "" {
				w.WriteHeader(409)
				json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"message": g.refuse}})
				return
			}
			out := []heldContent{}
			for _, s := range in.SHAs {
				out = append(out, g.items[s])
			}
			json.NewEncoder(w).Encode(map[string]any{"items": out})
		case "/app/release":
			json.NewEncoder(w).Encode(map[string]bool{"ok": true})
		case "/app/finished":
			gone := []string{}
			for _, s := range in.SHAs {
				if g.gone[s] {
					gone = append(gone, s)
				}
			}
			json.NewEncoder(w).Encode(map[string]any{"gone": gone})
		}
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close(); os.RemoveAll(dir) })
	return galleryClient(filepath.Join(dir, "g"))
}

func (g *fakeGallery) took() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := strings.Join(g.asked, ", ")
	g.asked = nil
	return out
}

func TestPurge(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, map[string]string{"alice-camera/2026-11/kept.jpg": "a gallery picture"}, map[string]string{"alice-camera/2026-11/kept.jpg": "a gallery picture"})
	dir := t.TempDir()
	jobs, ownResult, m1 := filepath.Join(dir, "jobs.json"), filepath.Join(dir, "gallery.json"), filepath.Join(dir, "m1.json")
	cfg, err := parsePurge("alice,bob", jobs, "gallery="+ownResult+",spare="+m1, "attic", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	// "junk" waits in the inbox; "gallery one" is what the gallery shows
	junk, other := spec("junk picture", "junk.jpg"), spec("another picture", "other.jpg")
	r.want(junk, 0, "junk picture", upPending, 0)
	r.want(other, 0, "another picture", upPending, 0)
	inboxFiles := func() []string {
		var out []string
		for k := range everything(r.library) {
			out = append(out, filepath.Base(k))
		}
		sort.Strings(out)
		return out
	}
	gallery := &fakeGallery{items: map[string]heldContent{}, gone: map[string]bool{}}
	pic := spec("a gallery picture", "kept.jpg")
	for _, s := range []uploadSpec{junk, other, pic} {
		gallery.items[s.SHA256] = heldContent{s.SHA256, s.Size, s.Name, false, []string{"alice-camera/2026-11/" + s.Name}}
	}
	client := gallery.serve(t)

	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	admin, _ := store.AddDevice("alice-phone")
	bob, _ := store.AddDevice("bob-phone")
	kid, _ := store.AddDevice("kid-phone")
	var hub *Hub
	var srv *httptest.Server
	now := time.Unix(1_900_000_000, 0)
	start := func(config PurgeConfig) {
		if srv != nil {
			srv.Close()
			hub.purge.db.Close()
		}
		r.restart()
		hub = NewHub(store)
		hub.checker, hub.uploader, hub.gallery = r.u.checker, r.u, client
		if hub.purge, err = OpenPurger(filepath.Join(dir, "purge.db"), config); err != nil {
			t.Fatal(err)
		}
		hub.purge.now = func() time.Time { return now }
		r.u.removed = hub.purge.Blocked
		srv = httptest.NewServer(hub.DeviceHandler())
	}
	start(cfg)
	defer func() { srv.Close() }()
	call := func(method, path, token, body string) (int, string) {
		req, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, strings.TrimSpace(string(b))
	}
	ask := func(path, token string, want int, shas ...string) {
		t.Helper()
		b, _ := json.Marshal(map[string]any{"shas": shas, "confirm": "delete"})
		if code, out := call("POST", path, token, string(b)); code != want {
			t.Fatal(path, code, out)
		}
	}
	items := func(token string) (map[string]purgeItem, bool) {
		code, out := call("GET", "/v1/purge", token, "")
		var in struct {
			Items     []purgeItem
			CanDelete bool
		}
		if code != 200 || json.Unmarshal([]byte(out), &in) != nil {
			t.Fatal(code, out)
		}
		m := map[string]purgeItem{}
		for _, i := range in.Items {
			m[i.SHA] = i
		}
		return m, in.CanDelete
	}
	check := func(token string, s uploadSpec) string {
		code, out := call("POST", "/v1/check", token, `{"files":[{"sha256":"`+s.SHA256+`","size":`+strconv.FormatInt(s.Size, 10)+`}]}`)
		var in struct{ States []string }
		if code != 200 || json.Unmarshal([]byte(out), &in) != nil {
			t.Fatal(code, out)
		}
		return in.States[0]
	}
	step := func() {
		t.Helper()
		if err := hub.PurgeStep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	published := func() []string {
		var in purgeJobs
		b, _ := os.ReadFile(jobs)
		json.Unmarshal(b, &in)
		var out []string
		for _, j := range in.Jobs {
			out = append(out, j.SHA)
		}
		return out
	}
	result := func(file, disk, state string, shas ...string) {
		var in diskResults
		in.Version, in.Disk = 1, disk
		for _, s := range shas {
			in.Results = append(in.Results, diskResult{s, state, ""})
		}
		if err := writeJSON(file, in, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// who may ask: only the administrator's phone, and only with the confirmation
	if _, can := items(bob); !can {
		t.Fatal("bob may delete too")
	}
	if _, can := items(kid); can {
		t.Fatal("another account may not")
	}
	ask("/v1/purge", kid, 403, junk.SHA256)
	ask("/v1/purge", "", 401, junk.SHA256)
	if code, _ := call("POST", "/v1/purge", admin, `{"shas":["`+junk.SHA256+`"]}`); code != 400 {
		t.Fatal("without confirm:", code)
	}
	many := make([]string, 21)
	for i := range many {
		many[i] = of(strings.Repeat("x", i+1)).SHA256
	}
	ask("/v1/purge", admin, 400, many...)
	if gallery.took() != "" {
		t.Fatal("refused requests reached the gallery")
	}
	// the gallery's refusal is final and nothing is recorded
	gallery.refuse = "another folder still keeps it"
	ask("/v1/purge", admin, 409, junk.SHA256)
	if got, _ := items(admin); len(got) != 0 || check(admin, junk) != "pending" {
		t.Fatal("recorded although refused")
	}
	gallery.refuse = ""
	gallery.took()

	// recorded: blocked at once, but nothing is erased during the grace time
	ask("/v1/purge", admin, 200, junk.SHA256, pic.SHA256)
	ask("/v1/purge", admin, 200, junk.SHA256) // asked again: nothing new
	if got := gallery.took(); got != "/app/hold alice" {
		t.Fatal(got)
	}
	if check(admin, junk) != "removed" || check(bob, pic) != "removed" || check(admin, other) != "pending" {
		t.Fatal("block:", check(admin, junk), check(bob, pic), check(admin, other))
	}
	r.want(junk, 0, "", upRemoved, 0)
	r.want(junk, 0, "junk picture", upRemoved, 0)
	r.want(pic, 0, "a gallery picture", upRemoved, 0)
	step()
	got, _ := items(admin)
	if !got[junk.SHA256].Cancellable || got[junk.SHA256].PhoneReady || len(published()) != 0 || len(inboxFiles()) != 2 {
		t.Fatalf("during the grace time: %+v %v %v", got[junk.SHA256], published(), inboxFiles())
	}
	// results that arrive before publication count for nothing
	result(ownResult, "gallery", "done", junk.SHA256)
	step()
	if got, _ = items(admin); got[junk.SHA256].Disks[1].State != "waiting" {
		t.Fatalf("%+v", got[junk.SHA256].Disks)
	}
	os.Remove(ownResult)
	// cancel while it is possible: unblocked and unlocked
	ask("/v1/purge/cancel", kid, 403, pic.SHA256)
	ask("/v1/purge/cancel", admin, 200, pic.SHA256)
	if check(bob, pic) == "removed" || gallery.took() != "/app/release alice" {
		t.Fatal("cancel")
	}

	// after the grace time: published, the inbox copy goes, no cancelling any more
	now = now.Add(2 * time.Minute)
	step()
	if strings.Join(inboxFiles(), " ") != "other.jpg" || len(published()) != 1 || published()[0] != junk.SHA256 {
		t.Fatal(inboxFiles(), published())
	}
	ask("/v1/purge/cancel", admin, 409, junk.SHA256)
	got, _ = items(admin)
	states := func(i purgeItem) string {
		var s []string
		for _, d := range i.Disks {
			s = append(s, d.Disk+"="+d.State)
		}
		return strings.Join(s, " ")
	}
	if states(got[junk.SHA256]) != "inbox=done gallery=waiting spare=waiting attic=not covered" || got[junk.SHA256].PhoneReady {
		t.Fatal(states(got[junk.SHA256]))
	}
	// a phone cannot report a deletion before it was allowed
	ask("/v1/purge/phone", admin, 200, junk.SHA256)
	if got, _ = items(admin); got[junk.SHA256].PhoneDone {
		t.Fatal("recorded too early")
	}
	result(ownResult, "gallery", "done", junk.SHA256, other.SHA256)
	result(m1, "spare", "problem", junk.SHA256)
	step()
	got, _ = items(admin)
	if got[junk.SHA256].PhoneReady || states(got[junk.SHA256]) != "inbox=done gallery=done spare=problem attic=not covered" || len(got) != 1 {
		t.Fatal(states(got[junk.SHA256]), len(got))
	}
	// a results file under the wrong disk name counts for nothing
	result(m1, "gallery", "done", junk.SHA256)
	if err := hub.PurgeStep(ctx); err == nil {
		t.Fatal("accepted another disk's results")
	}
	if got, _ = items(admin); got[junk.SHA256].PhoneReady {
		t.Fatal("ready on another disk's results")
	}
	gallery.took()
	result(m1, "spare", "done", junk.SHA256)
	step()
	got, _ = items(admin)
	if !got[junk.SHA256].PhoneReady || len(published()) != 0 || gallery.took() != "/app/finished alice" {
		t.Fatal("all done:", states(got[junk.SHA256]), published())
	}
	// done stays done, whatever a later results file says
	result(m1, "spare", "problem", junk.SHA256)
	gallery.gone[junk.SHA256] = true
	step()
	step()
	if got, _ = items(admin); !got[junk.SHA256].PhoneReady {
		t.Fatal("done was taken back")
	}
	if g := gallery.took(); g != "/app/finished alice" {
		t.Fatal("the gallery is told until it has forgotten, and then no more:", g)
	}
	ask("/v1/purge/phone", bob, 200, junk.SHA256)
	mine, _ := items(bob)
	theirs, _ := items(admin)
	if !mine[junk.SHA256].PhoneDone || theirs[junk.SHA256].PhoneDone {
		t.Fatal("each phone has its own state")
	}

	// the block outlives a restart, and switching removals off
	off, _ := parsePurge("", "", "", "", 0)
	for _, c := range []PurgeConfig{cfg, off} {
		start(c)
		if check(admin, junk) != "removed" {
			t.Fatal("the block was lost")
		}
		r.want(junk, 0, "junk picture", upRemoved, 0)
	}
	if _, can := items(admin); can {
		t.Fatal("switched off, but offered")
	}
	ask("/v1/purge", admin, 403, other.SHA256)
	if got, _ = items(admin); got[junk.SHA256].PhoneReady {
		t.Fatal("without disks configured no phone may delete")
	}
	if strings.Join(inboxFiles(), " ") != "other.jpg" {
		t.Fatal(inboxFiles())
	}
	r.before = r.gallery()
}

// An upload that is complete but not yet published must not get in after the record.
func TestPurgeBlocksUploadInFlight(t *testing.T) {
	r := newRig(t, nil, nil)
	p, err := OpenPurger(filepath.Join(t.TempDir(), "purge.db"), PurgeConfig{})
	if err != nil {
		t.Fatal(err)
	}
	r.u.removed = p.Blocked
	s := spec("half sent picture", "x.jpg")
	r.want(s, 0, "half ", upSend, 5)
	p.db.Exec("INSERT INTO purge (sha256, size, name, video, paths, device, at, publish_at) VALUES (?,?,'x',0,'[]','alice-phone',0,0)", s.SHA256, s.Size)
	r.want(s, 5, "sent picture", upRemoved, 0)
	if len(everything(r.library)) != 0 || len(everything(r.staging)) != 0 || len(everything(r.outbox)) != 0 {
		t.Fatal("something of it was kept:", everything(r.inbox))
	}
	// a record that cannot be read refuses uploads rather than letting them in
	p.db.Close()
	if reply, code, err := r.call(spec("any other", "y.jpg"), 0, "any other"); err == nil || code != 503 || len(everything(r.library)) != 0 {
		t.Fatal("accepted with no readable record:", reply, code, err)
	}
}

// A damaged inbox file is not erased.
func TestPurgeKeepsWhatDoesNotMatch(t *testing.T) {
	r := newRig(t, nil, nil)
	s := spec("junk picture", "junk.jpg")
	r.want(s, 0, "junk picture", upPending, 0)
	var path string
	for k := range everything(r.library) {
		path = filepath.Join(r.library, k)
	}
	os.WriteFile(path, []byte("JUNK PICTURE"), 0o644)
	state, detail, err := r.u.dropInbox(context.Background(), s.content)
	if err != nil || state != "problem" {
		t.Fatal(state, detail, err)
	}
	if b, _ := os.ReadFile(path); string(b) != "JUNK PICTURE" {
		t.Fatal("it was erased")
	}
}

func TestParsePurge(t *testing.T) {
	for _, bad := range [][4]string{{"alice", "", "gallery=/a", ""}, {"alice", "/j", "", ""}, {"alice", "j", "gallery=/a", ""}, {"alice", "/j", "inbox=/a", ""},
		{"alice", "/j", "gallery=a", ""}, {"alice", "/j", "gallery=/a,gallery=/b", ""}, {"alice", "/j", "gallery=/a", "gallery"}, {"J A", "/j", "gallery=/a", ""}} {
		if _, err := parsePurge(bad[0], bad[1], bad[2], bad[3], time.Minute); err == nil {
			t.Error("accepted", bad)
		}
	}
}

// The seven days: the phone that asked may delete once the gallery's copy is
// reread; nothing on any server disk changes; an agent can revert.
func TestPurgeGrace(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, map[string]string{"alice-camera/2026-11/good.jpg": "a good gallery copy", "alice-camera/2026-11/bad.jpg": "will be damaged"},
		map[string]string{"alice-camera/2026-11/good.jpg": "a good gallery copy", "alice-camera/2026-11/bad.jpg": "will be damaged"})
	dir := t.TempDir()
	good, bad := spec("a good gallery copy", "good.jpg"), spec("will be damaged", "bad.jpg")
	if err := os.WriteFile(filepath.Join(r.media, "alice-camera/2026-11/bad.jpg"), []byte("WILL BE DAMAGED"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.before = r.gallery()
	gallery := &fakeGallery{items: map[string]heldContent{}, gone: map[string]bool{}}
	for _, s := range []uploadSpec{good, bad} {
		gallery.items[s.SHA256] = heldContent{s.SHA256, s.Size, s.Name, false, []string{"alice-camera/2026-11/" + s.Name}}
	}
	// a record file made by the build before this one: no gallery_ok column, one old row
	db := filepath.Join(dir, "purge.db")
	old, err := sql.Open("sqlite", db)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec(purgeSchema + `INSERT INTO purge VALUES ('` + strings.Repeat("a", 64) + `',5,'erased.jpg',0,'["x/erased.jpg"]','alice-phone',1,1,1,1);`); err != nil {
		t.Fatal(err)
	}
	old.Close()
	jobs := filepath.Join(dir, "jobs.json")
	cfg, err := parsePurge("alice,bob", jobs, "gallery="+filepath.Join(dir, "gallery.json"), "attic", 7*24*time.Hour)
	if err != nil || strings.Join(cfg.Users, " ") != "alice bob" {
		t.Fatal(cfg, err)
	}
	p, err := OpenPurger(db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if gone, err := p.Blocked(ctx, strings.Repeat("a", 64)); err != nil || !gone {
		t.Fatal("the old record was lost:", gone, err)
	}
	now := time.Unix(1_900_000_000, 0)
	p.now = func() time.Time { return now }
	store, err := OpenStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub := NewHub(store)
	hub.checker, hub.uploader, hub.gallery, hub.purge = r.u.checker, r.u, gallery.serve(t), p
	r.u.removed = p.Blocked
	if err := hub.StartRemoval(ctx, "bob-phone", "bob", []string{good.SHA256, bad.SHA256}); err != nil {
		t.Fatal(err)
	}
	ready := func(device, sha string) bool {
		t.Helper()
		items, err := p.list(ctx, device)
		if err != nil {
			t.Fatal(err)
		}
		for _, i := range items {
			if i.SHA == sha {
				return i.PhoneReady
			}
		}
		t.Fatal("not listed", sha)
		return false
	}
	if ready("bob-phone", good.SHA256) {
		t.Fatal("ready before the gallery copy was reread")
	}
	step := func() {
		t.Helper()
		if err := hub.PurgeStep(ctx); err != nil {
			t.Fatal(err)
		}
	}
	step()
	if !ready("bob-phone", good.SHA256) {
		t.Fatal("the asking phone should be able to delete now")
	}
	if ready("bob-phone", bad.SHA256) {
		t.Fatal("no good gallery copy: the phone must keep its own")
	}
	if ready("alice-phone", good.SHA256) || ready("bob-phone-2", good.SHA256) {
		t.Fatal("other phones wait for the disks, even of the same account")
	}
	// nothing on the servers happens for seven days
	now = now.Add(7*24*time.Hour - time.Second)
	step()
	var in purgeJobs
	b, _ := os.ReadFile(jobs)
	if err := json.Unmarshal(b, &in); err != nil || len(in.Jobs) != 1 || in.Jobs[0].SHA != strings.Repeat("a", 64) {
		t.Fatal("only the old, already published one may be in the jobs:", string(b))
	}
	queue := func() map[string]queued {
		q, err := p.Queue(ctx)
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]queued{}
		for _, x := range q {
			m[x.Name] = x
		}
		return m
	}
	if q := queue()["good.jpg"]; q.State != "waiting" || !q.GalleryOK || q.AskedBy != "bob-phone" || q.ErasableAt == "" {
		t.Fatalf("%+v", q)
	}
	// revert: unblocked, and the gallery is asked to restore
	gallery.took()
	if _, err := hub.Revert(ctx, good.SHA256[:8]); err == nil {
		t.Fatal("a short prefix was accepted")
	}
	name, err := hub.Revert(ctx, good.SHA256[:12])
	if err != nil || name != "good.jpg" {
		t.Fatal(name, err)
	}
	if got := gallery.took(); got != "/app/release alice restore=true" {
		t.Fatal(got)
	}
	if gone, _ := p.Blocked(ctx, good.SHA256); gone {
		t.Fatal("still blocked after revert")
	}
	// day seven: published, and then there is no way back
	now = now.Add(2 * time.Second)
	step()
	if _, err := hub.Revert(ctx, bad.SHA256); err == nil {
		t.Fatal("reverted after the wait was over")
	}
	if q := queue(); q["bad.jpg"].State != "due" || q["good.jpg"].Name != "" {
		t.Fatalf("%+v", q)
	}
	if _, err := hub.Revert(ctx, strings.Repeat("a", 64)); err == nil {
		t.Fatal("reverted an old published one")
	}
	// switched off: no phone is told it may delete early
	p.db.Exec("UPDATE purge SET gallery_ok = 1")
	p.cfg = PurgeConfig{}
	if ready("bob-phone", bad.SHA256) {
		t.Fatal("switched off, yet a phone may delete")
	}
}
