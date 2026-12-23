//go:build linux

package diskspace

import "syscall"

// blockSize is the unit f_bavail counts in: statvfs reports it in f_frsize,
// which can differ from the preferred I/O size f_bsize.
func blockSize(st *syscall.Statfs_t) uint64 {
	if st.Frsize > 0 {
		return uint64(st.Frsize)
	}
	return uint64(st.Bsize)
}
