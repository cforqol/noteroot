package vault

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"time"

	"noteroot/internal/crypt"
)

// Encryption at rest is transparent to callers: Read/Write/Stat speak
// plaintext, the files on disk are ciphertext whenever the vault's root is
// registered in crypt.Keys. A plaintext file inside an encrypted vault is
// still readable, so a conversion that was interrupted midway never makes
// a note unreadable.

func (v *Vault) state() crypt.State { return crypt.Keys.Lookup(v.root) }

// encode returns the bytes to store for content.
// path is sealed into the header and only set in the opaque layout.
func (v *Vault) encode(content []byte, mtime time.Time, path string) ([]byte, error) {
	st := v.state()
	if !st.Enabled {
		return content, nil
	}
	k, err := st.Require()
	if err != nil {
		return nil, err
	}
	defer k.Zero()
	return crypt.SealMeta(k, content, crypt.Meta{MTime: mtime, Path: path})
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

// plainStat maps an on-disk file to its plaintext size and real mtime. An
// encrypted file's size is a padding bucket and its mtime is normalized, so
// both come from the sealed header; a locked vault falls back to the disk.
func (v *Vault) plainStat(abs string, fi os.FileInfo) (int64, time.Time) {
	info, ok := v.state().InspectFile(abs, fi.Size())
	if !ok {
		return fi.Size(), fi.ModTime()
	}
	if info.Meta.MTime.IsZero() { // version 1: the disk still has the truth
		return info.PlainSize, fi.ModTime()
	}
	return info.PlainSize, info.Meta.MTime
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
	mu := v.stripe(clean)
	mu.Lock()
	defer mu.Unlock()
	abs, err := v.resolve(clean)
	if err != nil {
		return false, err
	}
	if v.remote == nil {
		return crypt.ConvertFile(abs, k, encrypt)
	}
	// The converted bytes reach the store before the local file changes, at
	// the same key (a plain or visibly named note keeps its name).
	key, err := v.remote.noteKey(clean, "")
	if err != nil {
		return false, err
	}
	return crypt.ConvertFileHook(abs, k, encrypt, func(tmp string) error {
		return v.remote.putFile(key, tmp)
	})
}

// ConvertFiles lists every vault-relative file Convert applies to: all
// regular, non-ignored files.
func (v *Vault) ConvertFiles() ([]string, error) {
	var out []string
	opaque := IsOpaque(v.root)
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
			if opaque && validID(path.Base(rel)) && path.Base(path.Dir(rel)) == path.Base(rel)[:2] {
				return nil // an opaque file: already converted
			}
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
	rm := t.vault.remote
	if rm == nil {
		return crypt.ConvertFile(filepath.Join(t.dir, name), k, encrypt)
	}
	if err := rm.use(); err != nil {
		return false, err
	}
	key, err := rm.Keys.TrashObject(name)
	if err != nil {
		return false, err
	}
	return crypt.ConvertFileHook(filepath.Join(t.dir, name), k, encrypt, func(tmp string) error {
		return rm.putFile(key, tmp)
	})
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
