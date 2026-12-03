package crypt

import (
	"errors"
	"path/filepath"
	"sync"
	"testing"
)

func TestKeyringLifecycle(t *testing.T) {
	r := NewKeyring()
	root := filepath.Join(t.TempDir(), "vault")

	if st := r.Lookup(root); st.Enabled {
		t.Fatal("unregistered root must be plain")
	}
	r.Enable(root)
	st := r.Lookup(root)
	if !st.Enabled || st.Key != nil {
		t.Fatalf("enabled but locked expected, got %+v", st)
	}
	if _, err := st.Require(); !errors.Is(err, ErrLocked) {
		t.Fatalf("want ErrLocked, got %v", err)
	}

	k := testKey(t)
	r.Unlock(root, k)
	st = r.Lookup(root)
	if st.Key == nil || *st.Key != k {
		t.Fatal("key not unlocked")
	}
	got, err := st.Require()
	if err != nil || got != k {
		t.Fatalf("require: %v", err)
	}

	// Mutating the returned copy must not change the stored key.
	st.Key.Zero()
	if again := r.Lookup(root); again.Key == nil || *again.Key != k {
		t.Fatal("lookup must hand out a copy")
	}

	r.Lock(root)
	if st := r.Lookup(root); !st.Enabled || st.Key != nil {
		t.Fatalf("lock must keep enabled, drop key: %+v", st)
	}

	r.Unlock(root, k)
	r.Disable(root)
	if st := r.Lookup(root); st.Enabled || st.Key != nil {
		t.Fatalf("disable must clear: %+v", st)
	}
}

func TestKeyringPlainRequire(t *testing.T) {
	st := State{}
	if _, err := st.Require(); err == nil {
		t.Fatal("Require on a plain state must error (no key)")
	}
}

func TestKeyringCleansPaths(t *testing.T) {
	r := NewKeyring()
	d := t.TempDir()
	r.Enable(d + "/x/../vault")
	if !r.Lookup(filepath.Join(d, "vault")).Enabled {
		t.Fatal("paths must be cleaned")
	}
}

func TestKeyringConcurrent(t *testing.T) {
	r := NewKeyring()
	k := testKey(t)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r.Enable("/r")
			r.Unlock("/r", k)
			_ = r.Lookup("/r")
			r.Lock("/r")
		}()
	}
	wg.Wait()
}
