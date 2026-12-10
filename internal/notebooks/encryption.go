package notebooks

import (
	"bytes"
	"encoding/base64"
	"errors"
	"os"

	"github.com/BurntSushi/toml"

	"noteroot/internal/crypt"
	"noteroot/internal/index"
)

// ErrNotEncrypted means an encryption operation was asked of a notebook
// that has encryption at rest switched off.
var ErrNotEncrypted = errors.New("notebook is not encrypted")

const encryptionKey = "encryption"

// Pending conversion directions recorded in the manifest so an
// interrupted run is resumed rather than forgotten.
const (
	PendingEncrypt = "encrypt"
	PendingDecrypt = "decrypt"
)

// Encryption is the [encryption] table of notebook.toml. It holds only
// non-secret key-derivation inputs; the password and the derived key are
// never written to disk.
type Encryption struct {
	Enabled   bool   `toml:"enabled"`
	Pending   string `toml:"pending,omitempty"`
	Salt      string `toml:"salt"`
	Time      uint32 `toml:"kdf_time"`
	MemoryKiB uint32 `toml:"kdf_memory_kib"`
	Threads   uint8  `toml:"kdf_threads"`
	Check     string `toml:"key_check"`
}

// NewEncryption wraps derived key parameters as an enabled manifest table.
func NewEncryption(p crypt.Params) *Encryption {
	b64 := base64.RawStdEncoding.EncodeToString
	return &Encryption{
		Enabled: true, Salt: b64(p.Salt), Check: b64(p.Check),
		Time: p.Time, MemoryKiB: p.MemoryKiB, Threads: p.Threads,
	}
}

// Params decodes the table back into key-derivation parameters.
func (e Encryption) Params() (crypt.Params, error) {
	salt, err := base64.RawStdEncoding.DecodeString(e.Salt)
	if err != nil {
		return crypt.Params{}, crypt.ErrBadParams
	}
	check, err := base64.RawStdEncoding.DecodeString(e.Check)
	if err != nil {
		return crypt.Params{}, crypt.ErrBadParams
	}
	return crypt.Params{Salt: salt, Time: e.Time, MemoryKiB: e.MemoryKiB, Threads: e.Threads, Check: check}, nil
}

// Encrypted reports whether the notebook stores its files encrypted.
func (m Manifest) Encrypted() bool { return m.Encryption != nil && m.Encryption.Enabled }

// CryptRoots are the directories whose files are encrypted; the keyring
// is keyed by them.
func (l Layout) CryptRoots() []string { return []string{l.Vault(), l.Resources()} }

func registerKeys(l Layout, m Manifest) {
	if !m.Encrypted() {
		return
	}
	for _, r := range l.CryptRoots() {
		crypt.Keys.Enable(r)
	}
	// The search index holds note text: keep it in memory only.
	index.SetVolatile(l.IndexDB(), true)
}

// SetEncryption persists (or, with nil, removes) the notebook's
// encryption table and keeps the keyring in step. The notebook value is
// replaced, not mutated, like SetTrashRetention.
func (r *Registry) SetEncryption(slug string, e *Encryption) (*Notebook, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	old, ok := r.byS[slug]
	if !ok {
		return nil, ErrNoNotebook
	}
	if e == nil {
		if err := removeManifestKey(old.Layout, encryptionKey); err != nil {
			return nil, err
		}
	} else if err := writeManifestKey(old.Layout, encryptionKey, e); err != nil {
		return nil, err
	}
	m := old.Manifest
	if e != nil {
		cp := *e
		m.Encryption = &cp
	} else {
		m.Encryption = nil
	}
	nb := &Notebook{Manifest: m, Layout: old.Layout}
	r.byS[slug] = nb
	if m.Encrypted() {
		registerKeys(nb.Layout, m)
	} else {
		for _, root := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(root)
		}
		index.SetVolatile(nb.Layout.IndexDB(), false)
	}
	return nb, nil
}

// Unlock checks password against the notebook's key check and, if it
// matches, loads the key into memory. A wrong password changes nothing.
func (r *Registry) Unlock(slug string, password []byte) error {
	nb, ok := r.Get(slug)
	if !ok {
		return ErrNoNotebook
	}
	if !nb.Manifest.Encrypted() {
		return ErrNotEncrypted
	}
	p, err := nb.Manifest.Encryption.Params()
	if err != nil {
		return err
	}
	k, err := p.Unlock(password)
	if err != nil {
		return err
	}
	defer k.Zero()
	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Unlock(root, k)
	}
	return nil
}

// Lock wipes the notebook's key from memory.
func (r *Registry) Lock(slug string) error {
	nb, ok := r.Get(slug)
	if !ok {
		return ErrNoNotebook
	}
	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Lock(root)
	}
	index.DropVolatile(nb.Layout.IndexDB())
	return nil
}

// Unlocked reports whether the notebook's key is loaded.
func (r *Registry) Unlocked(slug string) bool {
	nb, ok := r.Get(slug)
	if !ok {
		return false
	}
	return crypt.Keys.Lookup(nb.Layout.Vault()).Key != nil
}

// moveKeys carries keyring state across a directory rename.
func moveKeys(from, to Layout) {
	f, t := from.CryptRoots(), to.CryptRoots()
	encrypted := false
	for i := range f {
		st := crypt.Keys.Lookup(f[i])
		if !st.Enabled {
			continue
		}
		encrypted = true
		crypt.Keys.Disable(f[i])
		crypt.Keys.Enable(t[i])
		if st.Key != nil {
			crypt.Keys.Unlock(t[i], *st.Key)
			st.Key.Zero()
		}
	}
	if encrypted {
		index.SetVolatile(from.IndexDB(), false)
		index.SetVolatile(to.IndexDB(), true)
	}
}

func dropKeys(l Layout) {
	for _, root := range l.CryptRoots() {
		crypt.Keys.Disable(root)
	}
	index.SetVolatile(l.IndexDB(), false)
}

// removeManifestKey deletes one top-level key from notebook.toml,
// preserving every other key, atomically.
func removeManifestKey(l Layout, key string) error {
	raw := map[string]any{}
	if _, err := toml.DecodeFile(l.Manifest(), &raw); err != nil {
		return err
	}
	delete(raw, key)
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(raw); err != nil {
		return err
	}
	return replaceManifest(l, buf.Bytes())
}

func replaceManifest(l Layout, data []byte) error {
	f, err := os.CreateTemp(l.Root(), ".notebook.toml-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, l.Manifest())
}
