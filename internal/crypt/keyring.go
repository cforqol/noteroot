package crypt

import (
	"errors"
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

// Keyring holds unlocked notebook keys in memory only. Keys are never
// persisted; a restart returns every encrypted notebook to locked.
type Keyring struct {
	mu sync.RWMutex
	m  map[string]*entry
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
	r.mu.Lock()
	defer r.mu.Unlock()
	if e := r.m[norm(root)]; e != nil && e.key != nil {
		e.key.Zero()
		e.key = nil
	}
}

// Disable wipes the key and treats root as plain again.
func (r *Keyring) Disable(root string) {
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
