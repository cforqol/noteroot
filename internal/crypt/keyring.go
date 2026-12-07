package crypt

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// ErrLocked means the notebook is encrypted and its key is not loaded.
var ErrLocked = errors.New("crypt: notebook is locked")

// State is a snapshot of one root's encryption status.
type State struct {
	// Enabled is true when files under the root are stored encrypted.
	Enabled bool
	// Key is a private copy of the unlocked key, nil while locked.
	Key *Key
}

// Require returns the key, or ErrLocked when the root is encrypted but
// locked. It also errors for a plain root, which has no key.
func (s State) Require() (Key, error) {
	if s.Key == nil {
		return Key{}, ErrLocked
	}
	return *s.Key, nil
}

// InspectFile returns the plaintext size and sealed metadata of the file at
// path (whose on-disk size is size) when it is encrypted and the key is
// loaded. ok is false for a plain file, a locked root or an unreadable one,
// and the caller then falls back to what the disk shows.
func (s State) InspectFile(path string, size int64) (info Info, ok bool) {
	if !s.Enabled || s.Key == nil {
		return Info{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return Info{}, false
	}
	defer func() { _ = f.Close() }()
	var hdr [len("NRENC\x00")]byte
	if n, _ := io.ReadFull(f, hdr[:]); !IsEncrypted(hdr[:n]) {
		return Info{}, false
	}
	info, err = Inspect(f, size, *s.Key)
	return info, err == nil
}

// Keyring holds unlocked notebook keys in memory only. Keys are never
// persisted; a restart returns every encrypted notebook to locked.
type Keyring struct {
	mu    sync.RWMutex
	m     map[string]*entry
	hooks []func(root string)
}

// OnRelease registers fn to run whenever a root's key is wiped, replaced
// or disabled, so caches that hold a copy of the key can drop it. fn runs
// after the keyring's own lock is released.
func (r *Keyring) OnRelease(fn func(root string)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hooks = append(r.hooks, fn)
}

func (r *Keyring) released(root string) {
	r.mu.RLock()
	hooks := append([]func(string){}, r.hooks...)
	r.mu.RUnlock()
	for _, fn := range hooks {
		fn(norm(root))
	}
}

type entry struct {
	key *Key
}

// NewKeyring returns an empty keyring.
func NewKeyring() *Keyring { return &Keyring{m: map[string]*entry{}} }

// Keys is the process-wide keyring used by the vault and resource store.
var Keys = NewKeyring()

func norm(root string) string { return filepath.Clean(root) }

// Enable marks root as encrypted. It starts locked unless Unlock follows.
func (r *Keyring) Enable(root string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.m[norm(root)]; !ok {
		r.m[norm(root)] = &entry{}
	}
}

// Unlock loads the key for root, enabling encryption if needed.
func (r *Keyring) Unlock(root string, k Key) {
	defer r.released(root)
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.m[norm(root)]
	if e == nil {
		e = &entry{}
		r.m[norm(root)] = e
	}
	if e.key != nil {
		e.key.Zero()
	}
	kk := k
	e.key = &kk
}

// Lock wipes the key but keeps root marked encrypted.
func (r *Keyring) Lock(root string) {
	defer r.released(root)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.m[norm(root)]; e != nil && e.key != nil {
		e.key.Zero()
		e.key = nil
	}
}

// Disable wipes the key and treats root as plain again.
func (r *Keyring) Disable(root string) {
	defer r.released(root)
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.m[norm(root)]; e != nil && e.key != nil {
		e.key.Zero()
	}
	delete(r.m, norm(root))
}

// Lookup returns the current state for root.
func (r *Keyring) Lookup(root string) State {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e := r.m[norm(root)]
	if e == nil {
		return State{}
	}
	st := State{Enabled: true}
	if e.key != nil {
		kk := *e.key
		st.Key = &kk
	}
	return st
}
