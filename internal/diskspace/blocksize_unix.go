//go:build unix && !linux

package diskspace

import "syscall"

// blockSize is the unit f_bavail counts in; these systems' Statfs_t has no
// separate fragment size, f_bsize is it.
func blockSize(st *syscall.Statfs_t) uint64 { return uint64(st.Bsize) }
