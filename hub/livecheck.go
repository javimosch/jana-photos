package hub

// "Is this file really there, now?" A person about to delete something large asks
// for one content on one disk. The gallery's disk is checked here, through the
// read-only media mount. Another disk is asked through a command that can only
// check (see deploy/replica/live-check). Nothing is ever written, and "could not
// check" is never reported as found or as missing.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	osexec "os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	checkFound     = "found"     // there: in a full check, read from the disk and identical
	checkMissing   = "missing"   // the disk answered and does not have it
	checkDifferent = "different" // there, but not the same size or content
	checkUnknown   = "unknown"   // could not be checked: says nothing about the file

	liveCheckTimeout = 15 * time.Minute
)

// galleryDisk is the name of the disk the gallery's own media is on (-gallery-disk).
// Phones get it with every check; removal results and live checks use the same name.
var galleryDisk = "gallery"

// setGalleryDisk must run before the settings that name disks are read.
func setGalleryDisk(name string) error {
	if !nameRe.MatchString(name) || name == "inbox" {
		return fmt.Errorf("-gallery-disk: bad name %q", name)
	}
	galleryDisk = name
	return nil
}

type liveResult struct {
	Disk   string `json:"disk"`
	Full   bool   `json:"full"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	At     int64  `json:"at"`
}

// parseLiveChecks reads "name=/path/to/command,name=...". The command is run as
// COMMAND quick|full SHA256 SIZE and prints {"status":...,"detail":...}.
func parseLiveChecks(spec string) (map[string]string, error) {
	out := map[string]string{}
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			continue
		}
		name, command, ok := strings.Cut(part, "=")
		if !ok || !nameRe.MatchString(name) || name == galleryDisk || !strings.HasPrefix(command, "/") || out[name] != "" || len(out) == 4 {
			return nil, fmt.Errorf("-live-checks: bad entry %q (name=/path, at most 4, not %s)", part, galleryDisk)
		}
		out[name] = command
	}
	return out, nil
}

// residentPages counts the pages of the open file that are in memory. Mapping reads nothing.
func residentPages(f *os.File, size int64) (int, error) {
	m, err := syscall.Mmap(int(f.Fd()), 0, int(size), syscall.PROT_READ, syscall.MAP_SHARED)
	if err != nil {
		return 0, err
	}
	defer syscall.Munmap(m)
	page := int64(os.Getpagesize())
	there := make([]byte, (size+page-1)/page)
	if _, _, e := syscall.Syscall(syscall.SYS_MINCORE, uintptr(unsafe.Pointer(&m[0])), uintptr(size), uintptr(unsafe.Pointer(&there[0]))); e != 0 {
		return 0, e
	}
	n := 0
	for _, b := range there {
		n += int(b & 1)
	}
	return n, nil
}

// dropCache makes the next read come from the disk, or says why that is not certain.
// On the gallery's disk (ntfs-3g) dropping the file's own pages was measured to be
// enough; elsewhere that is not assumed.
func dropCache(f *os.File, size int64) error {
	if err := f.Sync(); err != nil && !errors.Is(err, syscall.EROFS) && !errors.Is(err, syscall.EINVAL) {
		return err
	}
	const dontNeed = 4
	if _, _, e := syscall.Syscall6(syscall.SYS_FADVISE64, f.Fd(), 0, 0, dontNeed, 0, 0); e != 0 {
		return e
	}
	left, err := residentPages(f, size)
	if err != nil {
		return err
	}
	if left > 0 {
		return errors.New("part of the file stayed in memory, so reading it would not test the disk")
	}
	return nil
}

// checkGallery looks at every path the inventory lists for the content.
func (c *Checker) checkGallery(ctx context.Context, k content, full bool) (string, string) {
	if err := c.storage(); err != nil {
		return checkUnknown, "the gallery disk is not available"
	}
	found, err := locate(ctx, c.sources[:1], k)
	if err != nil {
		return checkUnknown, "the gallery inventory cannot be read"
	}
	if len(found) == 0 {
		return checkMissing, "the gallery's inventory does not list it"
	}
	status, detail := checkMissing, "listed, but the file is not there"
	for _, l := range found {
		s, d := c.checkPath(ctx, k, l, full)
		// the disk may have vanished during the look: then nothing was learned
		if err := c.storage(); err != nil {
			return checkUnknown, "the gallery disk went away during the check"
		}
		if s == checkFound {
			return s, d
		}
		if s == checkUnknown || (s == checkDifferent && status == checkMissing) {
			status, detail = s, d
		}
	}
	return status, detail
}

func (c *Checker) checkPath(ctx context.Context, k content, l location, full bool) (string, string) {
	path, before, err := statIn(l.root, l.rel)
	if errors.Is(err, fs.ErrNotExist) {
		return checkMissing, "listed, but the file is not there"
	}
	if err != nil {
		return checkUnknown, "the file cannot be looked at"
	}
	if before.Size() != k.Size {
		return checkDifferent, "the file there has another size"
	}
	if !full {
		return checkFound, "the file is there with the right size (content not reread)"
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return checkUnknown, "the file cannot be opened"
	}
	defer f.Close()
	if err := dropCache(f, k.Size); err != nil {
		return checkUnknown, err.Error()
	}
	h := sha256.New()
	n, err := io.Copy(h, &slowReader{ctx: ctx, r: f, start: time.Now()})
	if err != nil {
		return checkUnknown, "reading the file failed"
	}
	if n != k.Size || hex.EncodeToString(h.Sum(nil)) != k.SHA256 {
		return checkDifferent, "the file's content does not match"
	}
	after, err := os.Lstat(path)
	if err != nil || !os.SameFile(before, after) || !after.ModTime().Equal(before.ModTime()) {
		return checkUnknown, "the file changed during the check"
	}
	return checkFound, "read from the disk: the content matches"
}

// checkRemote runs the disk's check command with validated arguments only.
func checkRemote(ctx context.Context, command string, k content, full bool) (string, string) {
	mode := "quick"
	if full {
		mode = "full"
	}
	cmd := osexec.CommandContext(ctx, command, mode, k.SHA256, strconv.FormatInt(k.Size, 10))
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.Output()
	if err != nil || len(out) > 4096 {
		return checkUnknown, "the disk cannot be reached"
	}
	var r struct{ Status, Detail string }
	if json.Unmarshal(out, &r) != nil || (r.Status != checkFound && r.Status != checkMissing && r.Status != checkDifferent && r.Status != checkUnknown) {
		return checkUnknown, "the disk gave an unreadable answer"
	}
	if len(r.Detail) > 200 {
		r.Detail = r.Detail[:200]
	}
	return r.Status, r.Detail
}

// serveItemCheck: POST {"sha256","size","disk","full"} -> liveResult, one disk at a
// time so that the phone can show each answer as it arrives.
func (h *Hub) serveItemCheck(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	name, known := h.store.Authenticate(token)
	if !ok || !known {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	if !h.allow(name) {
		http.Error(w, "slow down", http.StatusTooManyRequests)
		return
	}
	var in struct {
		SHA256 string `json:"sha256"`
		Size   int64  `json:"size"`
		Disk   string `json:"disk"`
		Full   bool   `json:"full"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 1<<10)).Decode(&in) != nil || !shaRe.MatchString(in.SHA256) || in.Size <= 0 || !nameRe.MatchString(in.Disk) {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if _, busy := h.checking.LoadOrStore(name, true); busy {
		http.Error(w, "one check at a time", http.StatusTooManyRequests)
		return
	}
	defer h.checking.Delete(name)
	ctx, cancel := context.WithTimeout(r.Context(), liveCheckTimeout)
	defer cancel()
	out := liveResult{Disk: in.Disk, Full: in.Full, Status: checkUnknown, Detail: "there is no live check for this disk"}
	k := content{in.SHA256, in.Size}
	if in.Disk == galleryDisk {
		if h.checker != nil {
			out.Status, out.Detail = h.checker.checkGallery(ctx, k, in.Full)
		}
	} else if command := h.liveChecks[in.Disk]; command != "" {
		out.Status, out.Detail = checkRemote(ctx, command, k, in.Full)
	}
	out.At = time.Now().Unix()
	log.Printf("%s: live check of %s on %s (full %v): %s", name, k.SHA256[:12], in.Disk, in.Full, out.Status)
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(out)
}
