package hub

// The disk the hub works on can be absent while its paths still exist: an empty
// directory on another disk. Writing there fills the wrong disk, and reading there
// makes every file look deleted. A Guard says whether the real disk is present.

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
)

// errUnavailable wraps every reason the storage cannot be used. Callers must then
// change nothing and conclude nothing.
var errUnavailable = errors.New("storage unavailable")

type Guard struct {
	Marker     string // a file that exists only on the real disk, created once by hand
	MountPoint string // optional: this directory must be a mount point
}

func devOf(p string) (uint64, uint32, error) {
	var st syscall.Stat_t
	if err := syscall.Lstat(p, &st); err != nil {
		return 0, 0, err
	}
	return uint64(st.Dev), st.Mode, nil
}

func isMountPoint(dir string) (bool, error) {
	d, _, err := devOf(dir)
	if err != nil {
		return false, err
	}
	parent, _, err := devOf(filepath.Dir(filepath.Clean(dir)))
	return d != parent, err
}

// Check passes only if the marker is a regular file and every directory is a real
// directory on the marker's filesystem. A dead FUSE mount fails the stat.
func (g Guard) Check(dirs ...string) error {
	bad := func(format string, a ...any) error {
		return fmt.Errorf("%w: %s", errUnavailable, fmt.Sprintf(format, a...))
	}
	if g.Marker == "" {
		return bad("no marker configured")
	}
	if g.MountPoint != "" {
		if ok, err := isMountPoint(g.MountPoint); err != nil || !ok {
			return bad("%s is not mounted (%v)", g.MountPoint, err)
		}
	}
	dev, mode, err := devOf(g.Marker)
	if err != nil {
		return bad("marker %s: %v", g.Marker, err)
	}
	if mode&syscall.S_IFMT != syscall.S_IFREG {
		return bad("marker %s is not a file", g.Marker)
	}
	for _, d := range dirs {
		got, mode, err := devOf(d)
		if errors.Is(err, fs.ErrNotExist) {
			return bad("%s does not exist", d)
		}
		if err != nil {
			return bad("%s: %v", d, err)
		}
		if mode&syscall.S_IFMT != syscall.S_IFDIR {
			return bad("%s is not a directory", d)
		}
		if got != dev {
			return bad("%s is not on the same disk as the marker", d)
		}
	}
	return nil
}
