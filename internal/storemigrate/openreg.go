package storemigrate

import (
	"errors"
	"os"
	"syscall"
)

var errNotRegular = errors.New("storemigrate: not a regular file")

// openRegular opens path for reading and keeps the file only when it is a
// regular file and, when want is given, the one want describes. The open is
// non-blocking: a FIFO swapped in for a file after the Lstat opens at once
// (and is then refused) instead of waiting for a writer that never comes.
func openRegular(path string, want os.FileInfo) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	got, err := f.Stat()
	if err != nil || !got.Mode().IsRegular() || (want != nil && !os.SameFile(got, want)) {
		_ = f.Close()
		if err == nil {
			err = errNotRegular
		}
		return nil, err
	}
	return f, nil
}
