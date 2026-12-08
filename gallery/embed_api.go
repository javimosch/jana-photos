package gallery

// What the single-process command (jana-photos serve) uses.

import (
	"errors"
	"fmt"
	"log"
	"strings"
)

// Serve runs the gallery until it fails; it ends the process on error.
func Serve(cfg ServerConfig) {
	if err := configureHDThumbs(cfg.HDSince, cfg.HDFolders); err != nil {
		log.Fatal(err)
	}
	startServer(cfg)
}

// SetPassword adds or updates a sign-in, creating the file if needed.
func SetPassword(authFile, user, password string) error { return setPassword(authFile, user, password) }

// RecordMetadata records capture date and camera for contents that have none yet.
func RecordMetadata(inventory, media string) (err error) {
	db, err := openIndexDB(inventory, "mode=rw&_pragma=busy_timeout(30000)&_pragma=synchronous(FULL)")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	rep := &indexReport{}
	if err := recordMeta(db, media, rep); err != nil {
		return err
	}
	if n := rep.Metadata.NotRead; len(n) > 0 {
		var some []string
		for _, x := range n[:min(len(n), 3)] {
			some = append(some, x.Path+": "+x.Reason)
		}
		return fmt.Errorf("metadata of %d file(s) not read (%s)", len(n), strings.Join(some, "; "))
	}
	return nil
}
