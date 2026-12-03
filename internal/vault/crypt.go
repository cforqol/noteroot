package vault

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"noteroot/internal/crypt"
)

// Encryption at rest is transparent to callers: Read/Write/Stat speak
// plaintext, the files on disk are ciphertext whenever the vault's root is
// registered in crypt.Keys. A plaintext file inside an encrypted vault is
// still readable, so a conversion that was interrupted midway never makes
// a note unreadable.

func (v *Vault) state() crypt.State { return crypt.Keys.Lookup(v.root) }

// encode returns the bytes to store for content.
func (v *Vault) encode(content []byte) ([]byte, error) {
	st := v.state()
	if !st.Enabled {
		return content, nil
	}
	k, err := st.Require()
	if err != nil {
		return nil, err
	}
	defer k.Zero()
	return crypt.Seal(k, content)
}

// decode returns the plaintext for stored bytes. Ciphertext without a
// loaded key yields crypt.ErrLocked, never the raw bytes.
func (v *Vault) decode(stored []byte) ([]byte, error) {
	if !crypt.IsEncrypted(stored) {
		return stored, nil
	}
	k, err := v.state().Require()
	if err != nil {
		return nil, err
	}
	defer k.Zero()
	return crypt.Open(k, stored)
}

// ReadFile reads an absolute path under the vault (or its trash) and
// returns the decrypted contents. Use it instead of os.ReadFile for note
// files.
func (v *Vault) ReadFile(abs string) ([]byte, error) {
	b, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	return v.decode(b)
}

// plainSize maps an on-disk size to the plaintext size.
func (v *Vault) plainSize(abs string, size int64) int64 {
	if !v.state().Enabled {
		return size
	}
	f, err := os.Open(abs)
	if err != nil {
		return size
	}
	defer func() { _ = f.Close() }()
	hdr := make([]byte, len("NRENC\x00"))
	if _, err := io.ReadFull(f, hdr); err != nil || !crypt.IsEncrypted(hdr) {
		return size
	}
	if n, err := crypt.PlaintextSize(size); err == nil {
		return n
	}
	return size
}

// Convert rewrites one note in place as ciphertext (encrypt) or plaintext
// (!encrypt) using the vault's loaded key. It serialises with Write on
// the same path and is a no-op for a file already in the target form.
func (v *Vault) Convert(rel string, encrypt bool) (bool, error) {
	clean, err := Rel(rel)
	if err != nil {
		return false, err
	}
	k, err := v.state().Require()
	if err != nil {
		return false, err
	}
	defer k.Zero()
	mu := stripeFor(clean)
	mu.Lock()
	defer mu.Unlock()
	abs, err := v.resolve(clean)
	if err != nil {
		return false, err
	}
	return crypt.ConvertFile(abs, k, encrypt)
}

// ConvertFiles lists every vault-relative file Convert applies to: all
// regular, non-ignored files.
func (v *Vault) ConvertFiles() ([]string, error) {
	var out []string
	err := filepath.WalkDir(v.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relOS, rerr := filepath.Rel(v.root, abs)
		if rerr != nil || relOS == "." {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if Ignored(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type().IsRegular() {
			out = append(out, rel)
		}
		return nil
	})
	return out, err
}

// Convert rewrites one trashed note, like Vault.Convert. Trash moves are
// serialised process-wide, so this takes the same lock.
func (t *Trash) Convert(name string, encrypt bool) (bool, error) {
	if !validName(name) {
		return false, errors.New("invalid trash name")
	}
	k, err := t.vault.state().Require()
	if err != nil {
		return false, err
	}
	defer k.Zero()
	trashMoveMu.Lock()
	defer trashMoveMu.Unlock()
	return crypt.ConvertFile(filepath.Join(t.dir, name), k, encrypt)
}

// ConvertNames lists the trashed note files Convert applies to.
func (t *Trash) ConvertNames() ([]string, error) {
	ents, err := os.ReadDir(t.dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.Type().IsRegular() && validName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
