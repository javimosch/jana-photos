package main

// The single-machine setup: one process serving the gallery and the phone service,
// which adds finished uploads to the photo folder itself. "setup" is run once; it
// makes the markers that let "serve" tell the real photo disk from an empty folder
// left where it was.

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"

	"jana-photos/gallery"
	"jana-photos/hub"
)

const (
	mediaMarker = ".jana-media-id"
	inboxMarker = ".inbox-id"
	setupFile   = "setup.json"
	dbName      = "gallery.db"
)

// account names also start phone names ("alice-phone"), which own "alice-*" folders
var userName = regexp.MustCompile(`^[a-z][a-z0-9]{0,15}$`)

type setup struct {
	Media string `json:"media"`
	User  string `json:"user"`
}

const setupUsage = `Usage: jana-photos setup -data DIR -media DIR -user NAME   (password on stdin)

Run once. The password is 10 characters or more. Creates the data folder (database, accounts, Trash, upload inbox), a marker
file in the photo folder, and your sign-in. Your photos are not changed.
`

const serveUsage = `Usage: jana-photos serve -data DIR [options]

Single machine: the web gallery and the phone service in one process. Finished phone
uploads are added to the photo folder (new files only, never overwritten), so this
process needs write access to it. Run "setup" and "index -apply" first.

  -web ADDR          web gallery (default 127.0.0.1:8090; plain HTTP)
  -phones ADDR       phone service, TLS (default :8791)
  -phone-url URL     https://HOST:PORT phones use; enables setup codes in the web page
  -apk FILE          Android app offered on the setup page
  -min-free-gb N     refuse uploads leaving less free space (default 20)
  -hide-small        the web gallery hides small images until asked (default: show all)
`

func within(parent, child string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && filepath.IsLocal(rel)
}

func folder(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	if st, err := os.Stat(abs); err != nil || !st.IsDir() {
		return "", fmt.Errorf("not a folder: %s", p)
	}
	return abs, nil
}

func readSetup(data string) (setup, error) {
	var s setup
	b, err := os.ReadFile(filepath.Join(data, setupFile))
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	return s, err
}

func create(file string) error {
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return f.Close()
}

func runSetup(args []string, stdin io.Reader, out io.Writer) error {
	flags := flag.NewFlagSet("setup", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	data := flags.String("data", "", "")
	media := flags.String("media", "", "")
	user := flags.String("user", "", "")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, setupUsage)
		return nil
	} else if err != nil || flags.NArg() > 0 || *data == "" || *media == "" || !userName.MatchString(*user) {
		return errors.New("setup needs -data, -media and -user (lower-case letters and digits, up to 16)\n" + setupUsage)
	}
	photos, err := folder(*media)
	if err != nil {
		return fmt.Errorf("-media: %w", err)
	}
	if err := os.MkdirAll(*data, 0o700); err != nil {
		return err
	}
	dir, err := folder(*data)
	if err != nil {
		return err
	}
	if within(dir, photos) || within(photos, dir) {
		return errors.New("the data folder and the photo folder must not contain each other")
	}
	old, err := readSetup(dir)
	switch {
	case err == nil && old.Media != photos:
		return fmt.Errorf("%s is already set up for %s", dir, old.Media)
	case err == nil:
		// never make the marker again: an empty folder left by an unmounted disk would pass
		if _, err := os.Stat(filepath.Join(photos, mediaMarker)); err != nil {
			return fmt.Errorf("the marker %s is gone: is the photo disk mounted?", mediaMarker)
		}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	line, err := bufio.NewReader(stdin).ReadString('\n')
	if err != nil && err != io.EOF {
		return err
	}
	if err := gallery.SetPassword(filepath.Join(dir, "auth.json"), *user, strings.TrimRight(line, "\r\n")); err != nil {
		return err
	}
	for _, d := range []string{"inbox", "hub", "thumbs", "import"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return err
		}
	}
	for _, f := range []string{filepath.Join(photos, mediaMarker), filepath.Join(dir, "inbox", inboxMarker)} {
		if err := create(f); err != nil {
			return err
		}
	}
	if old.User == "" {
		b, err := json.Marshal(setup{photos, *user})
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, setupFile), b, 0o600); err != nil {
			return err
		}
	}
	fmt.Fprintf(out, "set up. Next:\n  jana-photos index -media %q -db %q          # preview, then add -apply\n  jana-photos serve -data %q          # serve -h lists the options other devices need\n",
		photos, filepath.Join(dir, dbName), dir)
	return nil
}

func runServe(args []string, out io.Writer) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	data := flags.String("data", "", "")
	web := flags.String("web", "127.0.0.1:8090", "")
	phones := flags.String("phones", ":8791", "")
	phoneURL := flags.String("phone-url", "", "")
	apk := flags.String("apk", "", "")
	hideSmall := flags.Bool("hide-small", false, "")
	minFree := flags.Int("min-free-gb", 20, "")
	if err := flags.Parse(args); errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(out, serveUsage)
		return nil
	} else if err != nil || flags.NArg() > 0 || *data == "" {
		return errors.New("serve needs -data\n" + serveUsage)
	}
	dir, err := folder(*data)
	if err != nil {
		return fmt.Errorf("-data: %w", err)
	}
	s, err := readSetup(dir)
	if err != nil {
		return fmt.Errorf("run setup first: %w", err)
	}
	marker := filepath.Join(s.Media, mediaMarker)
	if err := (hub.Guard{Marker: marker}).Check(s.Media); err != nil {
		return fmt.Errorf("the photo folder is not there, not starting: %w", err)
	}
	if *apk != "" {
		if *apk, err = filepath.Abs(*apk); err != nil {
			return err
		}
	}
	// short relative names: a Unix socket's path has a small length limit
	if err := os.Chdir(dir); err != nil {
		return err
	}
	// held until the process ends: a second one must not take over the sockets
	lock, err := os.OpenFile("serve.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("jana-photos is already serving this data folder")
	}
	if _, err := os.Stat(dbName); err != nil {
		return fmt.Errorf("no database yet; run: jana-photos index -media %q -db %q -apply", s.Media, filepath.Join(dir, dbName))
	}
	// before anything reads it: undo what a killed process left half written
	if err := hub.RecoverInventory(dbName); err != nil {
		return err
	}
	hub.AfterImport = gallery.RecordMetadata
	// also makes the metadata tables, which the gallery looks for when it starts
	if err := gallery.RecordMetadata(dbName, s.Media); err != nil {
		log.Print(err)
	}
	phoneArgs := []string{"-data", "hub", "serve", "-addr", *phones,
		"-inventory", dbName, "-media", s.Media, "-media-marker", marker,
		"-inbox", "inbox", "-inbox-marker", filepath.Join("inbox", inboxMarker),
		"-min-free-gb", strconv.Itoa(*minFree), "-import", "import", "-gallery-socket", "app.sock"}
	cfg := gallery.ServerConfig{Addr: *web, MediaRoot: s.Media, DBPath: dbName, ThumbDir: "thumbs", EditsDB: "edits.db",
		AuthFile: "auth.json", LocalSignIn: true, Admin: s.User, AppSocket: "app.sock", APK: *apk, HideSmall: *hideSmall, MaxConcurrent: 3,
		HDSince: "all"} // sharp thumbnails: the small legacy ones look blocky
	if *phoneURL != "" {
		phoneArgs = append(phoneArgs, "-enrol-socket", "enrol.sock", "-enrol-url", *phoneURL)
		cfg.HubEnrolSocket = "enrol.sock"
	}
	if _, port, ok := strings.Cut(*web, ":"); ok {
		cfg.Port, _ = strconv.Atoi(port)
	}
	log.Printf("web gallery on %s, phone service on %s", *web, *phones)
	// either part ends the whole process if it fails
	go func() {
		hub.Run(phoneArgs)
		log.Fatal("the phone service stopped")
	}()
	gallery.Serve(cfg)
	return errors.New("the web gallery stopped")
}
