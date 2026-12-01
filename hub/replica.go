package hub

// Other copies of the gallery's contents, as reported by the machine that holds
// them (replica/media1_sync.py verify). A report is what was true when it was
// made: it is shown to people, and never justifies deleting anything.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxReportBytes = 64 << 20

type replicaReport struct {
	name, path string
	skips      []string // kinds this disk is not sent (parseSkips); the app must not wait for them

	mu        sync.Mutex
	stamp     fs.FileInfo // of the file last read
	checkedAt int64       // 0: no usable report
	verified  map[content]int64
	failure   string // logged once per change
}

// replicaState answers for the files of one check, in the same order.
type replicaState struct {
	Name       string   `json:"name"`
	CheckedAt  int64    `json:"checkedAt"`            // unix seconds; 0 means there is no usable report
	VerifiedAt []int64  `json:"verifiedAt,omitempty"` // last successful reread; 0 means not proven there
	Skips      []string `json:"skips,omitempty"`      // "video": videos are not copied to this disk
}

// parseReplicas reads "name=path,name=path".
func parseReplicas(spec string) ([]*replicaReport, error) {
	var out []*replicaReport
	seen := map[string]bool{}
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			continue
		}
		name, path, ok := strings.Cut(part, "=")
		if !ok || !nameRe.MatchString(name) || path == "" || seen[name] || len(out) == 4 {
			return nil, fmt.Errorf("-replica-reports: bad entry %q (name=path, at most 4)", part)
		}
		seen[name] = true
		out = append(out, &replicaReport{name: name, path: path})
	}
	return out, nil
}

// parseSkips reads "name=video,...": the replicas that are not sent a kind. It must
// match the "accepts" of the copy config (deploy/replica/sync/replicas.json).
func parseSkips(spec string, replicas []*replicaReport) error {
	for _, part := range strings.Split(spec, ",") {
		if part == "" {
			continue
		}
		name, kind, _ := strings.Cut(part, "=")
		found := false
		for _, r := range replicas {
			if r.name == name && kind == "video" && r.skips == nil {
				r.skips, found = []string{kind}, true
			}
		}
		if !found {
			return fmt.Errorf("-replica-skips: bad entry %q (a name from -replica-reports =video, once)", part)
		}
	}
	return nil
}

func (r *replicaReport) skipsVideoAt(path string) bool {
	if len(r.skips) == 0 {
		return false
	}
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".mov", ".avi", ".mkv", ".wmv", ".3gp":
		return true
	}
	return false
}

func readReport(path, name string) (int64, map[content]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxReportBytes+1))
	if err != nil {
		return 0, nil, err
	}
	if len(b) > maxReportBytes {
		return 0, nil, errors.New("too large")
	}
	var in struct {
		Version   int                  `json:"version"`
		Replica   string               `json:"replica"`
		CheckedAt int64                `json:"checkedAt"`
		Files     [][3]json.RawMessage `json:"files"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return 0, nil, err
	}
	if in.Version != 1 || in.Replica != name || in.CheckedAt <= 0 {
		return 0, nil, errors.New("not a version 1 report for this replica")
	}
	out := make(map[content]int64, len(in.Files))
	for _, row := range in.Files {
		var k content
		var at int64
		if json.Unmarshal(row[0], &k.SHA256) != nil || json.Unmarshal(row[1], &k.Size) != nil || json.Unmarshal(row[2], &at) != nil ||
			!shaRe.MatchString(k.SHA256) || k.Size <= 0 || at <= 0 {
			return 0, nil, errors.New("bad entry")
		}
		out[k] = at
	}
	return in.CheckedAt, out, nil
}

// lookup rereads the report when the file was replaced. A report that cannot be
// read says nothing: earlier contents are forgotten, not repeated.
func (r *replicaReport) lookup(files []content) replicaState {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, err := os.Stat(r.path)
	if err == nil && (r.stamp == nil || !os.SameFile(st, r.stamp) || st.Size() != r.stamp.Size() || !st.ModTime().Equal(r.stamp.ModTime())) {
		r.checkedAt, r.verified, err = readReport(r.path, r.name)
		r.stamp = st // a bad file is not parsed again until it changes
		failure := ""
		if err != nil {
			failure = err.Error()
		}
		r.note(failure)
	} else if err != nil {
		r.stamp, r.checkedAt, r.verified = nil, 0, nil
		r.note(err.Error())
	}
	out := replicaState{Name: r.name, CheckedAt: r.checkedAt, Skips: r.skips}
	if r.checkedAt > 0 {
		out.VerifiedAt = make([]int64, len(files))
		for i, f := range files {
			out.VerifiedAt[i] = r.verified[f]
		}
	}
	return out
}

func (r *replicaReport) note(failure string) {
	if failure != "" && failure != r.failure {
		log.Printf("replica %s: report unusable: %s", r.name, failure)
	}
	r.failure = failure
}
