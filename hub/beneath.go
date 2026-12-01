package hub

// The placer runs as the host on files a container controls, and the container can
// swap any of them for a link at any moment. So a path is never resolved as a
// string: it is walked one component at a time from an open directory, refusing
// links, and what was opened is what gets used.

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

var errUnsafePath = errors.New("unsafe path")

// openBeneath opens base/rel. No component may be a symbolic link; the last one
// must be a regular file, or a directory if wantDir.
func openBeneath(base, rel string, wantDir bool) (*os.File, error) {
	if !fs.ValidPath(rel) || rel == "." {
		return nil, errUnsafePath
	}
	fd, err := syscall.Open(base, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: base, Err: err}
	}
	parts := strings.Split(rel, "/")
	for i, p := range parts {
		last := i == len(parts)-1
		flags := syscall.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_CLOEXEC | syscall.O_NONBLOCK // a FIFO must not hang us
		if !last || wantDir {
			flags |= syscall.O_DIRECTORY
		}
		next, err := syscall.Openat(fd, p, flags, 0)
		syscall.Close(fd)
		if err != nil {
			return nil, &fs.PathError{Op: "openat", Path: rel, Err: err}
		}
		fd = next
	}
	f := os.NewFile(uintptr(fd), rel)
	st, err := f.Stat()
	if err != nil || (wantDir && !st.IsDir()) || (!wantDir && !st.Mode().IsRegular()) {
		f.Close()
		return nil, errors.Join(errUnsafePath, err)
	}
	return f, nil
}

func readBeneath(base, rel string, max int64) ([]byte, error) {
	f, err := openBeneath(base, rel, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(b)) > max {
		err = errors.New("file too large")
	}
	return b, err
}
