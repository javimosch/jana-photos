// Package hub is the server side of the Android app ("jana-photos hub"). Phones reach it over TLS (certificate pinned); administration is only
// possible through an owner-only Unix socket on the same machine.
package hub

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

var shaPrefixRe = regexp.MustCompile(`^[0-9a-f]{12,64}$`)

const usage = `jana-photos hub [-data DIR] <command>

  serve [-addr :8791] [-inventory DB -media DIR -media-marker FILE [-inbox DIR -inbox-marker FILE [-prune]]]
        [-import DIR]     (single machine: add finished uploads to the gallery; implies -prune)
        [-gallery-disk NAME] [-replica-reports spare=FILE] [-replica-skips spare=video] [-enrol-socket SOCK -enrol-url https://HOST:PORT]
        [-live-checks spare=/COMMAND] [-gallery-socket SOCK]
        [-purge-users A,B -purge-jobs FILE -purge-results disk=FILE,... [-purge-waiting attic] [-purge-grace 2m]]
                           run the hub
  place ...                (disk host) copy finished uploads into the gallery media; see place -h
  register ...             (gallery host) add placed files to the gallery inventory; see register -h
  snapshot FROM TO         consistent copy, renamed into place; skipped while unchanged
  recover DB               roll back what a killed writer left half done
  fingerprint              certificate SHA-256 to enter in the app
  devices                  state of all devices (hub must be running)
  removals                 the permanent-removal queue (hub must be running)
  revert SHA               cancel a waiting removal and restore it from Trash
  wanted [-days N] DEVICE REPLICA
                           gallery files the device holds that the replica's report lacks
  add NAME                 new device; prints its token once
  revoke NAME              remove a device and drop its connection
  send NAME CMD [ARGS]     queue status|pause|resume|scan|list_dirs|set_folders|set_uploads (ARGS is JSON)
                           set_uploads {"enabled":true,"selection":{"DCIM/Camera":["2025","2026-03","*"]},"baseRevision":N}`

// Run runs a hub command; args are what follows "hub". It exits the process on error.
func Run(argv []string) {
	top := flag.NewFlagSet("hub", flag.ExitOnError)
	data := top.String("data", "data", "state directory")
	top.Usage = func() { fmt.Fprintln(os.Stderr, usage) }
	top.Parse(argv)
	args := top.Args()
	if len(args) == 0 {
		top.Usage()
		os.Exit(2)
	}
	sock := filepath.Join(*data, "admin.sock")
	var err error
	switch {
	case args[0] == "serve":
		fs := flag.NewFlagSet("serve", flag.ExitOnError)
		addr := fs.String("addr", ":8791", "device listen address (TLS)")
		inventory := fs.String("inventory", "", "gallery inventory database, opened read-only (empty = no content checks)")
		media := fs.String("media", "", "media root the inventory paths are relative to")
		rate := fs.Int64("verify-mbps", 20, "MB/s limit for rehashing stored files (0 = none)")
		marker := fs.String("media-marker", "", "required with -media: a file that exists only on the media's real disk")
		inbox := fs.String("inbox", "", "enables uploads: an EXISTING directory for them (the gallery is never written)")
		inboxMarker := fs.String("inbox-marker", "", "required with -inbox: a file that exists only on the inbox's real disk")
		minFree := fs.Int64("min-free-gb", 20, "refuse uploads that would leave less free space than this")
		prune := fs.Bool("prune", false, "delete inbox copies once the gallery holds a verified one")
		importState := fs.String("import", "", "single machine: this process adds finished uploads to -media and -inventory (which it then writes); DIR keeps its state")
		skips := fs.String("replica-skips", "", "name=video: that replica is not sent videos")
		reports := fs.String("replica-reports", "", "name=path,... verification reports of other copies, shown to devices")
		enrolSocket := fs.String("enrol-socket", "", "Unix socket for the gallery: setup codes for new phones, nothing else")
		enrolURL := fs.String("enrol-url", "", "required with -enrol-socket: the https://host[:port] phones connect to")
		galleryName := fs.String("gallery-disk", "gallery", "name of the disk the gallery media is on, as phones and removal results call it")
		liveSpec := fs.String("live-checks", "", "name=/command,... that check one file on another disk on request")
		gallerySocket := fs.String("gallery-socket", "", "the gallery's -app-socket: lets phones browse what is backed up (view only)")
		purgeUsers := fs.String("purge-users", "", "account,... that may permanently remove what is in Trash; empty = nobody")
		purgeJobsFile := fs.String("purge-jobs", "", "with -purge-users: the jobs file the disk jobs read")
		purgeResults := fs.String("purge-results", "", "with -purge-users: disk=/FILE,... each disk job's results; all must be done")
		purgeWaiting := fs.String("purge-waiting", "", "disks without a removal job, shown as possibly still holding copies")
		purgeGrace := fs.Duration("purge-grace", 7*24*time.Hour, "how long nothing on the servers is touched, and a removal can be cancelled")
		fs.Parse(args[1:])
		badName := setGalleryDisk(*galleryName)
		purgeCfg, badPurge := parsePurge(*purgeUsers, *purgeJobsFile, *purgeResults, *purgeWaiting, *purgeGrace)
		live, badLive := parseLiveChecks(*liveSpec)
		replicas, bad := parseReplicas(*reports)
		bad = errors.Join(bad, parseSkips(*skips, replicas))
		bad = errors.Join(bad, badName, badLive, badPurge, checkFloor(*minFree))
		var checker *Checker
		switch {
		case (*inventory == "") != (*media == ""):
			err = errors.New("-inventory and -media go together")
		case *media != "" && *marker == "":
			err = errors.New("-media needs -media-marker")
		case *importState != "" && *inbox == "":
			err = errors.New("-import needs -inbox")
		case *inbox != "" && (*media == "" || *inboxMarker == ""):
			err = errors.New("-inbox needs -inventory, -media and -inbox-marker")
		case *inventory != "":
			if checker, err = OpenChecker(*inventory, *media, *rate*1_000_000); err == nil {
				checker.guard = &Guard{Marker: *marker}
				if gone := checker.storage(); gone != nil {
					log.Printf("%v (checks are refused until it is back)", gone)
				}
			}
		}
		if err = errors.Join(err, bad); err == nil {
			var imports *importConfig
			if *importState != "" {
				imports = &importConfig{*importState, *inventory, *media, Guard{Marker: *marker}}
				*prune = true
			}
			err = serve(*data, sock, *addr, checker, uploadConfig{*inbox, *inboxMarker, *minFree << 30, *prune, imports}, replicas, enrolConfig{*enrolSocket, *enrolURL}, live, *gallerySocket, purgeCfg)
		}
	case args[0] == "recover" && len(args) == 2:
		err = RecoverInventory(args[1])
	case args[0] == "snapshot" && len(args) == 3:
		var wrote bool
		if wrote, err = RefreshSnapshot(args[1], args[2], 1<<30); wrote {
			log.Printf("snapshot written: %s", args[2])
		}
	case args[0] == "place":
		err = placeCommand(args[1:])
	case args[0] == "register":
		err = registerCommand(args[1:])
	case args[0] == "fingerprint":
		var fp string
		if err = os.MkdirAll(*data, 0o700); err == nil {
			if _, fp, err = loadCert(*data); err == nil {
				fmt.Println(fp)
			}
		}
	case args[0] == "wanted":
		err = wantedCommand(sock, args[1:])
	case args[0] == "removals" && len(args) == 1:
		err = admin(sock, "GET", "/removals", nil)
	case args[0] == "revert" && len(args) == 2 && shaPrefixRe.MatchString(args[1]):
		err = admin(sock, "POST", "/removals/"+args[1]+"/revert", nil)
	case args[0] == "devices" && len(args) == 1:
		err = admin(sock, "GET", "/devices", nil)
	case args[0] == "add" && len(args) == 2:
		err = admin(sock, "POST", "/devices/"+args[1], nil)
	case args[0] == "revoke" && len(args) == 2:
		err = admin(sock, "DELETE", "/devices/"+args[1], nil)
	case args[0] == "send" && (len(args) == 3 || len(args) == 4):
		in := map[string]any{"cmd": args[2]}
		if len(args) == 4 {
			in["args"] = json.RawMessage(args[3])
		}
		var b []byte
		if b, err = json.Marshal(in); err == nil {
			err = admin(sock, "POST", "/devices/"+args[1]+"/commands", b)
		}
	default:
		top.Usage()
		os.Exit(2)
	}
	if errors.Is(err, errUnavailable) {
		log.Print(err)
		os.Exit(exitUnavailable)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func admin(sock, method, path string, body []byte) error {
	return call(os.Stdout, sock, method, path, body)
}

func adminTo(out io.Writer, sock, method, path string) error {
	return call(out, sock, method, path, nil)
}

func call(out io.Writer, sock, method, path string, body []byte) error {
	c := &http.Client{Timeout: 20 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		}}}
	req, err := http.NewRequest(method, "http://hub"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if _, err := io.Copy(out, res.Body); err != nil {
		return err
	}
	if res.StatusCode != 200 {
		return errors.New(res.Status)
	}
	return nil
}

// listenAdmin creates the socket readable by its owner only.
func listenAdmin(sock string) (net.Listener, error) {
	if c, err := net.Dial("unix", sock); err == nil {
		c.Close()
		return nil, errors.New("a hub is already running on this data directory")
	}
	os.Remove(sock)
	old := syscall.Umask(0o177)
	defer syscall.Umask(old)
	return net.Listen("unix", sock)
}

type uploadConfig struct {
	inbox, marker string
	minFree       int64
	prune         bool
	imports       *importConfig // nil: another job brings uploads into the gallery
}

type importConfig struct {
	state, inventory, media string
	guard                   Guard
}

// wantedCommand prints sha256<TAB>size<TAB>gallery path lines (several paths of one
// content are several lines), and a summary on stderr.
func wantedCommand(sock string, args []string) error {
	fs := flag.NewFlagSet("wanted", flag.ExitOnError)
	days := fs.Int("days", 7, "only files the device was seen holding in this many days")
	fs.Parse(args)
	if fs.NArg() != 2 || !nameRe.MatchString(fs.Arg(0)) || !nameRe.MatchString(fs.Arg(1)) {
		return errors.New("usage: wanted [-days N] DEVICE REPLICA")
	}
	var body bytes.Buffer
	if err := adminTo(&body, sock, "GET", fmt.Sprintf("/wanted/%s/%s?days=%d", fs.Arg(0), fs.Arg(1), *days)); err != nil {
		os.Stderr.Write(body.Bytes())
		return err
	}
	var w Wanted
	if err := json.Unmarshal(body.Bytes(), &w); err != nil {
		return err
	}
	for _, f := range w.Files {
		for _, p := range f.Paths {
			fmt.Printf("%s\t%d\t%s\n", f.SHA256, f.Size, p)
		}
	}
	fmt.Fprintf(os.Stderr, "%s holds %d files the gallery has (seen in %d days): %d proven on %s (report of %s), %d lack it (%.2f GB), %d no longer listed\n",
		w.Device, w.Seen, *days, w.OnReplica, w.Replica, time.Unix(w.ReportAt, 0).UTC().Format("2006-01-02 15:04 UTC"),
		len(w.Files), float64(w.Bytes)/1e9, w.NotListed)
	return nil
}

// hardFloorGB: nothing that writes to a backup disk may be told to leave less free.
const hardFloorGB = 1

func checkFloor(gb int64) error {
	if gb < hardFloorGB {
		return fmt.Errorf("-min-free-gb must be at least %d: a backup disk is never filled", hardFloorGB)
	}
	return nil
}

// exitUnavailable is EX_TEMPFAIL: the disk is missing, nothing was done, try later.
const exitUnavailable = 75

func report(v any) error {
	e := json.NewEncoder(os.Stdout)
	e.SetIndent("", " ")
	return e.Encode(v)
}

func placeCommand(args []string) error {
	var c PlaceConfig
	var labels string
	fs := flag.NewFlagSet("place", flag.ExitOnError)
	fs.StringVar(&c.Base, "base", "", "trusted directory containing the inbox, e.g. /mnt/media")
	fs.StringVar(&c.Inbox, "inbox", "", "inbox relative to -base; links are refused below -base")
	fs.StringVar(&c.Media, "media", "", "gallery media root")
	fs.StringVar(&c.State, "state", "", "directory on this machine's own disk for the lock and daily totals")
	fs.StringVar(&c.InboxGuard.Marker, "inbox-marker", "", "file that exists only on the real disk, in the inbox")
	fs.StringVar(&c.MediaGuard.Marker, "media-marker", "", "file that exists only on the real disk, in the media root")
	fs.StringVar(&c.MediaGuard.MountPoint, "mountpoint", "", "directory that must be a mount point")
	fs.StringVar(&labels, "labels", "", "comma-separated folders it may add to, e.g. alice-camera")
	maxFile := fs.Int64("max-file-gb", 8, "largest file")
	daily := fs.Int64("daily-gb", 10, "most data per UTC day")
	fs.IntVar(&c.DailyFiles, "daily-files", 2000, "most files per UTC day")
	minFree := fs.Int64("min-free-gb", 100, "leave at least this much free")
	fs.BoolVar(&c.Apply, "apply", false, "copy the files; without it only list them")
	fs.Parse(args)
	if c.Base == "" || c.Inbox == "" || c.Media == "" || c.State == "" || labels == "" || fs.NArg() > 0 {
		return errors.New("place needs -base, -inbox, -media, -state, -labels and both markers")
	}
	if err := checkFloor(*minFree); err != nil {
		return err
	}
	c.Labels = strings.Split(labels, ",")
	c.MaxFile, c.DailyBytes, c.MinFree = *maxFile<<30, *daily<<30, *minFree<<30
	c.InboxGuard.MountPoint = c.MediaGuard.MountPoint
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := Place(ctx, c)
	err = errors.Join(err, report(rep))
	if err == nil && len(rep.Refused) > 0 {
		err = fmt.Errorf("%d inbox entries were refused", len(rep.Refused))
	}
	return err
}

func registerCommand(args []string) error {
	c := RegisterConfig{KeepFree: 1 << 30}
	fs := flag.NewFlagSet("register", flag.ExitOnError)
	fs.StringVar(&c.Gallery, "gallery", "", "the gallery's live inventory")
	fs.StringVar(&c.Media, "media", "", "the gallery's media root (read-only is fine)")
	fs.StringVar(&c.MediaGuard.Marker, "media-marker", "", "file that exists only on the real disk")
	fs.StringVar(&c.MediaGuard.MountPoint, "mountpoint", "", "directory that must be a mount point")
	fs.StringVar(&c.Backup, "backup", "", "with -apply: copy the inventory here before changing it (required)")
	fs.BoolVar(&c.Apply, "apply", false, "add the rows; without it only list them")
	fs.IntVar(&c.Limit, "limit", 0, "add at most this many files")
	fs.Parse(args)
	if c.Gallery == "" || c.Media == "" || fs.NArg() > 0 {
		return errors.New("register needs -gallery, -media and -media-marker")
	}
	if c.Apply && c.Backup == "" {
		return errors.New("-apply needs -backup")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	rep, err := Register(ctx, c)
	err = errors.Join(err, report(rep))
	if err == nil && len(rep.Failed) > 0 {
		err = fmt.Errorf("%d placed files could not be registered", len(rep.Failed))
	}
	return err
}

type enrolConfig struct{ socket, url string }

func serve(data, sock, addr string, checker *Checker, uploads uploadConfig, replicas []*replicaReport, enrol enrolConfig, live map[string]string, gallerySocket string, purgeCfg PurgeConfig) error {
	if err := os.MkdirAll(data, 0o700); err != nil {
		return err
	}
	al, err := listenAdmin(sock) // first, so a second instance never touches the state
	if err != nil {
		return err
	}
	store, err := OpenStore(data)
	if err != nil {
		return err
	}
	cert, fp, err := loadCert(data)
	if err != nil {
		return err
	}
	hub := NewHub(store)
	hub.checker = checker
	hub.replicas = replicas
	hub.liveChecks = live
	if gallerySocket != "" {
		hub.gallery = galleryClient(gallerySocket)
		log.Printf("phones can browse the gallery through %s", gallerySocket)
	}
	if checker != nil {
		if hub.seen, err = OpenSeen(filepath.Join(data, "seen.db")); err != nil {
			return fmt.Errorf("seen.db: %w", err)
		}
	}
	if uploads.inbox != "" {
		u, err := OpenUploader(checker, filepath.Join(data, "uploads.db"), uploads.inbox, Guard{Marker: uploads.marker}, uploads.minFree)
		if err != nil {
			return fmt.Errorf("uploads: %w", err)
		}
		hub.uploader = u
		go u.Run(context.Background(), uploads.prune)
		log.Printf("uploads ENABLED: inbox %s, prune %v", uploads.inbox, uploads.prune)
	}
	// the record is opened whether or not new removals are allowed: its block must hold
	if checker != nil {
		if hub.purge, err = OpenPurger(filepath.Join(data, "purge.db"), purgeCfg); err != nil {
			return fmt.Errorf("purge.db: %w", err)
		}
		if hub.uploader != nil {
			hub.uploader.removed = hub.purge.Blocked
		}
		if len(purgeCfg.Users) > 0 {
			if hub.gallery == nil {
				return errors.New("-purge-users needs -gallery-socket")
			}
			go hub.RunPurge(context.Background())
			log.Printf("permanent removal ENABLED for %s: disks %v, not covered %v, cancel within %v", strings.Join(purgeCfg.Users, ", "),
				hub.purge.required(), purgeCfg.Waiting, purgeCfg.Grace)
		}
	} else if len(purgeCfg.Users) > 0 {
		return errors.New("-purge-users needs -inventory")
	}
	if c := uploads.imports; c != nil {
		if hub.uploader == nil || hub.uploader.removed == nil {
			return errors.New("-import needs uploads and the removal record")
		}
		im := &Importer{uploader: hub.uploader, inventory: c.inventory, media: c.media, guard: c.guard, state: c.state}
		go im.Run(context.Background())
		log.Printf("single machine: finished uploads are added to the gallery media %s", c.media)
	}
	srv := &http.Server{Addr: addr, Handler: hub.DeviceHandler(),
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12},
		TLSNextProto:      map[string]func(*http.Server, *tls.Conn, http.Handler){}, // WebSocket needs HTTP/1.1
		ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 8 << 10}
	if checker != nil {
		go checker.Run(context.Background())
	}
	errc := make(chan error, 3)
	if enrol.socket != "" || enrol.url != "" {
		if enrol.socket == "" || enrol.url == "" {
			return errors.New("-enrol-socket and -enrol-url go together")
		}
		if hub.enrol, err = NewEnrolment(store, enrol.url, fp); err != nil {
			return err
		}
		el, err := listenAdmin(enrol.socket) // owner only, like the admin socket
		if err != nil {
			return fmt.Errorf("-enrol-socket: %w", err)
		}
		go func() {
			errc <- (&http.Server{Handler: hub.EnrolHandler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second}).Serve(el)
		}()
		log.Printf("phone setup codes on %s, phones told to use %s", enrol.socket, enrol.url)
	}
	go func() { errc <- (&http.Server{Handler: hub.AdminHandler()}).Serve(al) }()
	go func() { errc <- srv.ListenAndServeTLS("", "") }()
	log.Printf("devices on %s (TLS), admin on %s, certificate %s", addr, sock, fp)
	return <-errc
}
