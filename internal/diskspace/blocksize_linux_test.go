//go:build linux

package diskspace

import (
	"syscall"
	"testing"
)

func TestBlockSize_isTheFragmentSizeStatvfsCountsBlocksIn(t *testing.T) {
	if got := blockSize(&syscall.Statfs_t{Bsize: 4096, Frsize: 1024}); got != 1024 {
		t.Fatalf("%d", got)
	}
	if got := blockSize(&syscall.Statfs_t{Bsize: 4096}); got != 4096 {
		t.Fatalf("no fragment size: %d", got)
	}
}
