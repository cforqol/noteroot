//go:build unix

package diskspace

import (
	"os"
	"path/filepath"
	"syscall"
)

// Probe measures the filesystem holding path; a path that does not exist yet
// is measured through its nearest existing parent.
func Probe(path string) (Usage, error) {
	p := filepath.Clean(path)
	var fi os.FileInfo
	for {
		var err error
		if fi, err = os.Stat(p); err == nil {
			break
		}
		parent := filepath.Dir(p)
		if !os.IsNotExist(err) || parent == p {
			return Usage{}, err
		}
		p = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(p, &st); err != nil {
		return Usage{}, err
	}
	u := Usage{FreeBytes: uint64(st.Bavail) * blockSize(&st)}
	if sys, ok := fi.Sys().(*syscall.Stat_t); ok {
		u.Device = uint64(sys.Dev)
	}
	return u, nil
}
