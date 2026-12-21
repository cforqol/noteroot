//go:build unix

package storemigrate

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// A FIFO put where an attachment is expected must never block a read.

func mkfifo(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(p, 0o600); err != nil {
		t.Skip("no mkfifo here")
	}
}

// within fails the test when f does not return in time.
func within(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked on a FIFO")
	}
}

func TestOpenRegular_refusesAFifoWithoutBlocking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "fifo")
	mkfifo(t, p)
	within(t, func() {
		if f, err := openRegular(p, nil); err == nil || f != nil || !errors.Is(err, errNotRegular) {
			t.Errorf("%v %v", f, err)
		}
	})
}

func TestOpenRegular_keepsOnlyTheFileThatWasChecked(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "f")
	write(t, p, "one")
	fi, _ := os.Lstat(p)
	f, err := openRegular(p, fi)
	if err != nil {
		t.Fatal(err)
	}
	_ = f.Close()
	swap(t, p, "two")
	if f, err := openRegular(p, fi); err == nil {
		_ = f.Close()
		t.Fatal("a swapped file was accepted")
	}
	if _, err := openRegular(filepath.Join(dir, "absent"), nil); err == nil {
		t.Fatal("no error")
	}
}

func TestCleanup_aFifoSwappedInAfterTheCheckIsKeptWithoutBlocking(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := e.both(0, "picture")
	p := blobPath(e.books[0], sha)
	e.st.failHead = func(string) error {
		_ = os.Remove(p)
		_ = syscall.Mkfifo(p, 0o600)
		return nil
	}
	within(t, func() {
		if r := e.run(context.Background()); r.Removed != 0 || r.Skipped != 1 {
			t.Errorf("%+v", r)
		}
	})
}

func TestCleanup_aFifoAsACandidateIsKept(t *testing.T) {
	e := newCleanEnv(t, "a")
	sha := shaOf("picture")
	mkfifo(t, blobPath(e.books[0], sha))
	_ = e.st.Store.Put(context.Background(), sha, strings.NewReader("picture"), 7)
	within(t, func() {
		if r := e.run(context.Background()); r.Removed != 0 || r.Skipped != 1 {
			t.Errorf("%+v", r)
		}
	})
}

func TestLocalStoreGet_aFifoIsNotFoundAndNeverBlocks(t *testing.T) {
	b := book(t, "a")
	sha := shaOf("picture")
	write(t, blobPath(b, sha), "picture")
	s := &LocalStore{ID: strings.Repeat("a", 32), Books: []LocalBook{b}}
	if _, err := s.Head(context.Background(), sha); err != nil { // builds the snapshot
		t.Fatal(err)
	}
	p := blobPath(b, sha)
	_ = os.Remove(p)
	mkfifo(t, p)
	within(t, func() {
		if rc, err := s.Get(context.Background(), sha); !errors.Is(err, objstore.ErrNotFound) {
			if rc != nil {
				_ = rc.Close()
			}
			t.Errorf("%v", err)
		}
	})
}
