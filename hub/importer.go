package hub

// Single-machine import ("serve -import"): this process runs place and register itself,
// so a finished upload reaches the gallery without a second machine or a timer. It is
// the same code, with the same checks: files are only added and never overwritten, a
// row appears only after the placed file is reread and matches, a missing disk stops it,
// and a killed run is simply run again. It also skips content recorded for removal.
//
// Without -import the hub never writes the gallery, as in the split setup.

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AfterImport, if set by the program, runs after rows were added to the inventory.
var AfterImport func(inventory, media string) error

const (
	importEvery = 5 * time.Second
	importRetry = time.Minute // when the same uploads could not be imported
)

type Importer struct {
	uploader  *Uploader
	inventory string
	media     string
	guard     Guard // the media disk's
	state     string

	tried   string // the waiting uploads at the last attempt that added nothing
	triedAt time.Time
	said    string // the last problem logged, to log changes only
}

func (im *Importer) waiting() (string, error) {
	if err := im.uploader.ready(); err != nil {
		return "", err
	}
	d, err := os.Open(im.uploader.outbox)
	if err != nil {
		return "", err
	}
	defer d.Close()
	names, err := listJSON(d)
	sort.Strings(names)
	return strings.Join(names, " "), err
}

func (im *Importer) configs() (PlaceConfig, RegisterConfig) {
	var blocked func(context.Context, string) (bool, error) = im.uploader.isRemoved
	inbox := im.uploader.inbox
	place := PlaceConfig{Base: filepath.Dir(inbox), Inbox: filepath.Base(inbox), Media: im.media, State: im.state,
		InboxGuard: im.uploader.guard, MediaGuard: im.guard, anyLabel: true, blocked: blocked,
		// the split setup's limits contain an untrusted inbox; here the same process filled it
		MaxFile: im.uploader.maxSize, DailyBytes: 1 << 62, DailyFiles: 1 << 30, MinFree: im.uploader.minFree, Apply: true}
	register := RegisterConfig{Gallery: im.inventory, Media: im.media, MediaGuard: im.guard,
		Backup: filepath.Join(im.state, "inventory-before-import.db"), KeepFree: hardFloorGB << 30, Apply: true, blocked: blocked}
	return place, register
}

// Step imports what waits. It returns how many rows were added.
func (im *Importer) Step(ctx context.Context) (added int, err error) {
	names, err := im.waiting()
	if err != nil || names == "" {
		return 0, err
	}
	if names == im.tried && time.Since(im.triedAt) < importRetry {
		return 0, nil
	}
	place, register := im.configs()
	placed, err := Place(ctx, place)
	if err != nil {
		return 0, err
	}
	registered, err := Register(ctx, register)
	added = len(registered.Added)
	var problems []string
	problems = append(problems, placed.Refused...)
	if placed.Waiting != "" {
		problems = append(problems, placed.Waiting)
	}
	problems = append(problems, registered.Failed...)
	if why := strings.Join(problems, "; "); why != im.said {
		if why != "" {
			log.Printf("import: %.600s", why)
		}
		im.said = why
	}
	if err != nil {
		return added, err
	}
	if added > 0 {
		log.Printf("import: %d file(s) added to the gallery", added)
		if AfterImport != nil {
			if err := AfterImport(im.inventory, im.media); err != nil {
				log.Printf("import: after adding: %v", err) // the files are in the gallery
			}
		}
	}
	// frees the inbox, after rereading each gallery copy
	pruned, err := im.uploader.Prune(ctx)
	if added == 0 && pruned == 0 {
		im.tried, im.triedAt = names, time.Now()
	} else {
		im.tried = ""
	}
	return added, err
}

func (im *Importer) Run(ctx context.Context) {
	t := time.NewTicker(importEvery)
	defer t.Stop()
	last := ""
	for {
		why := ""
		if _, err := im.Step(ctx); err != nil && !errors.Is(err, context.Canceled) {
			why = err.Error()
		}
		if why != last && why != "" {
			log.Printf("import stopped, will retry: %s", why)
		}
		last = why
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
