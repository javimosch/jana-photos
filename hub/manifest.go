package hub

// What the three steps say to each other, as small JSON files written atomically.
//
//	hub -> disk host:  <inbox>/outbox/<id>.json         "this library file is complete"
//	disk host -> gallery host: <media>/.hub-receipts/<id>.json  "I put this file there"
//
// The outbox is writable by containers, so the disk host trusts nothing in it. Receipts are
// on the part of the disk the gallery host mounts read-only.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	receiptDir  = ".hub-receipts"
	maxManifest = 4 << 10
	maxListed   = 20000
)

type row struct {
	Rel   string `json:"rel"`
	Size  int64  `json:"size"`
	Mtime int64  `json:"mtime"`
	SHA   string `json:"sha256"`
}

// id depends on the content only: one piece of content is placed once.
func (r row) id() string { return fmt.Sprintf("%s-%d.json", r.SHA, r.Size) }

// checkRow refuses anything but <label>/<yyyy-mm>/<safe media name>.
func checkRow(r row) error {
	parts := strings.Split(r.Rel, "/")
	if len(parts) != 3 || !nsRe.MatchString(parts[0]) || !monthRe.MatchString(parts[1]) || !shaRe.MatchString(r.SHA) || r.Size <= 0 {
		return errors.New("unexpected entry")
	}
	if clean, err := safeName(parts[2]); err != nil || clean != parts[2] {
		return errors.New("unexpected file name")
	}
	return nil
}

func writeJSON(p string, v any, mode os.FileMode) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(p), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if err = errors.Join(err, f.Chmod(mode), f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), p); err != nil {
		return err
	}
	return syncDir(filepath.Dir(p))
}

// listJSON returns the names of the manifests in an open directory.
func listJSON(d *os.File) ([]string, error) {
	names, err := d.Readdirnames(maxListed + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(names) > maxListed {
		return nil, errors.New("too many entries")
	}
	out := names[:0]
	for _, n := range names {
		if strings.HasSuffix(n, ".json") && !strings.HasPrefix(n, ".") {
			out = append(out, n)
		}
	}
	return out, nil
}
