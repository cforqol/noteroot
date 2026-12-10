package vault

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// OpaqueConverter moves a vault's notes into the opaque layout (Encrypt)
// or back to plain names (Decrypt), one note at a time and crash-safely
// (ADR 0006, #216). The order is what makes it safe: the new copy is
// written and synced first, the manifest is saved next, and only then is
// the old copy removed, so at every instant each note exists in at least
// one form the vault can read. Both directions are idempotent, so an
// interrupted run is resumed by running it again.
type OpaqueConverter struct {
	v   *Vault
	idx *NameIndex
	key crypt.Key

	legacy []string // plain files to remove once the manifest is saved
	ids    []string // opaque files to remove once the manifest is saved
	// stale are the store keys of the forms the conversion replaced; they go
	// after the manifest is saved and the local files are removed.
	stale []string
}

// NewOpaqueConverter returns a converter for an unlocked vault that is in
// the opaque layout (see InitOpaque).
func (v *Vault) NewOpaqueConverter() (*OpaqueConverter, error) {
	st := v.state()
	if !st.Enabled || st.Key == nil {
		return nil, crypt.ErrLocked
	}
	idx, err := v.index()
	if err != nil {
		return nil, err
	}
	if idx == nil {
		return nil, errors.New("vault: the opaque layout is not switched on")
	}
	return &OpaqueConverter{v: v, idx: idx, key: *st.Key}, nil
}

// Owns reports whether the name index holds the note at rel.
func (c *OpaqueConverter) Owns(rel string) bool {
	clean, err := Rel(rel)
	if err != nil {
		return false
	}
	_, ok := c.idx.Lookup(clean)
	return ok
}

// Close wipes the converter's copy of the key.
func (c *OpaqueConverter) Close() { c.key.Zero() }

// Encrypt moves the plain-named file at rel into the opaque layout. It
// reports whether it changed anything. A file that the index already knows
// (a retry after the manifest was saved) only has its plain copy removed.
func (c *OpaqueConverter) Encrypt(rel string) (bool, error) {
	clean, err := Rel(rel)
	if err != nil {
		return false, err
	}
	// A note the index already knows (a retry after the manifest was saved)
	// only has its plain copy removed, and that copy may be gone already.
	if id, ok := c.idx.Lookup(clean); ok {
		if _, err := os.Stat(filepath.Join(c.v.root, FileFor(id))); err == nil {
			if abs, err := c.v.resolve(clean); err == nil {
				c.legacy = append(c.legacy, abs)
			}
			c.stale = c.v.remote.staleKey(c.stale, clean, "")
			return true, nil
		}
		c.idx.Remove(clean) // an entry without its file: convert afresh
	}
	abs, err := c.v.resolve(clean)
	if err != nil {
		return false, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("vault: %s is not a regular file", filepath.Base(abs))
	}

	src, err := os.Open(abs)
	if err != nil {
		return false, err
	}
	defer func() { _ = src.Close() }()
	mtime := fi.ModTime()
	var in io.Reader = src
	var hdr [6]byte
	if n, _ := io.ReadFull(src, hdr[:]); crypt.IsEncrypted(hdr[:n]) {
		if _, err := src.Seek(0, io.SeekStart); err != nil {
			return false, err
		}
		r, err := crypt.NewReader(src, c.key)
		if err != nil {
			return false, err
		}
		if m := r.Meta().MTime; !m.IsZero() {
			mtime = m
		}
		in = r
	} else if _, err := src.Seek(0, io.SeekStart); err != nil {
		return false, err
	}

	id := NewID()
	for {
		if _, taken := c.idx.PathOf(id); !taken {
			break
		}
		id = NewID()
	}
	parent, err := c.v.resolveParent(FileFor(id))
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(parent, "."+id+".conv.*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	w, err := crypt.NewWriterMeta(tmp, c.key, crypt.Meta{Path: clean, MTime: mtime})
	if err == nil {
		if _, err = io.Copy(w, in); err == nil {
			err = w.Close()
		}
	}
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	if err := os.Chtimes(tmpName, crypt.NormalizedTime, crypt.NormalizedTime); err != nil {
		return false, err
	}
	// The sealed object reaches the store before the local file appears.
	if rm := c.v.remote; rm != nil {
		key, err := rm.noteKey("", id)
		if err != nil {
			return false, err
		}
		if err := rm.putFile(key, tmpName); err != nil {
			return false, err
		}
	}
	if err := os.Rename(tmpName, filepath.Join(parent, id)); err != nil {
		return false, err
	}
	syncDir(parent)
	if err := c.idx.Adopt(id, clean); err != nil {
		_ = os.Remove(filepath.Join(parent, id))
		return false, err
	}
	c.legacy = append(c.legacy, abs)
	c.stale = c.v.remote.staleKey(c.stale, clean, "")
	return true, nil
}

// Decrypt moves the indexed note at rel back to a plain file at its path,
// restoring the sealed mtime. The opaque file stays until the manifest has
// been saved without it.
func (c *OpaqueConverter) Decrypt(rel string) (bool, error) {
	clean, err := Rel(rel)
	if err != nil {
		return false, err
	}
	id, ok := c.idx.Lookup(clean)
	if !ok {
		return false, ErrNotFound
	}
	src, err := c.v.resolve(FileFor(id))
	if err != nil {
		return false, err
	}
	f, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	r, err := crypt.NewReader(f, c.key)
	if err != nil {
		return false, err
	}
	parent, err := c.v.resolveParent(clean)
	if err != nil {
		return false, err
	}
	dest := filepath.Join(parent, filepath.Base(filepath.FromSlash(clean)))
	tmp, err := os.CreateTemp(parent, ".conv.*")
	if err != nil {
		return false, err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	_, err = io.Copy(tmp, r)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return false, err
	}
	mtime := r.Meta().MTime
	if mtime.IsZero() {
		mtime = time.Now()
	}
	if err := os.Chtimes(tmpName, mtime, mtime); err != nil {
		return false, err
	}
	// The plain object reaches the store before the plain file appears.
	if rm := c.v.remote; rm != nil {
		key, err := rm.noteKey(clean, "")
		if err != nil {
			return false, err
		}
		if err := rm.putFile(key, tmpName); err != nil {
			return false, err
		}
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return false, err
	}
	syncDir(parent)
	c.idx.Remove(clean)
	c.ids = append(c.ids, src)
	c.stale = c.v.remote.staleKey(c.stale, "", id)
	return true, nil
}

// Flush saves the manifest and only then removes the files the converted
// notes replaced.
func (c *OpaqueConverter) Flush() error {
	if len(c.legacy) == 0 && len(c.ids) == 0 && len(c.stale) == 0 {
		return nil
	}
	if err := c.idx.Save(); err != nil {
		return err
	}
	for _, p := range c.legacy {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
		c.pruneEmptyParents(filepath.Dir(p))
	}
	for _, p := range c.ids {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			return err
		}
	}
	// Last, the store objects of the replaced forms: a failure keeps them
	// listed, so the next flush (or a resumed run) removes them.
	if rm := c.v.remote; rm != nil {
		for len(c.stale) > 0 {
			if err := rm.del(c.stale[0]); err != nil {
				return err
			}
			c.stale = c.stale[1:]
		}
	}
	c.legacy, c.ids, c.stale = nil, nil, nil
	return nil
}

// Finish ends a run; encrypt says which direction it was. After an encrypt it saves the manifest and sweeps the
// converted copies an earlier crash left unreferenced. After a decrypt it
// creates the explicit folders on disk, removes the manifest and the empty
// fan-out folders: the vault is plain-named again.
func (c *OpaqueConverter) Finish(encrypt bool) error {
	defer c.Close()
	if err := c.Flush(); err != nil {
		return err
	}
	if encrypt {
		if err := c.idx.Save(); err != nil {
			return err
		}
		if err := c.sweepOrphans(); err != nil {
			return err
		}
		return c.sweepStore(true)
	}
	if err := c.sweepStore(false); err != nil {
		return err
	}
	for _, d := range c.idx.Dirs() {
		if err := os.MkdirAll(filepath.Join(c.v.root, filepath.FromSlash(d)), 0o755); err != nil {
			return err
		}
	}
	if err := os.Remove(filepath.Join(c.v.root, ManifestFile)); err != nil && !os.IsNotExist(err) {
		return err
	}
	dropNames(c.v.root)
	return c.removeEmptyFanOut()
}

// walkIDFiles calls fn for every id-shaped file in a fan-out folder.
func (c *OpaqueConverter) walkIDFiles(fn func(abs, id string) error) error {
	return filepath.WalkDir(c.v.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if abs != c.v.root && strings.HasPrefix(d.Name(), ".") {
				return fs.SkipDir
			}
			return nil
		}
		name := d.Name()
		if d.Type().IsRegular() && validID(name) && filepath.Base(filepath.Dir(abs)) == name[:2] {
			return fn(abs, name)
		}
		return nil
	})
}

// sweepOrphans removes opaque files the index does not reference: copies a
// crashed run converted but never recorded. The plain originals were still
// there (nothing is removed before the manifest is saved), so nothing is
// lost.
func (c *OpaqueConverter) sweepOrphans() error {
	if err := c.sweepTemps(); err != nil {
		return err
	}
	return c.walkIDFiles(func(abs, id string) error {
		if _, ok := c.idx.PathOf(id); ok {
			return nil
		}
		if err := os.Remove(abs); err != nil && !os.IsNotExist(err) {
			return err
		}
		if rm := c.v.remote; rm != nil {
			key, err := rm.noteKey("", id)
			if err != nil {
				return err
			}
			return rm.del(key)
		}
		return nil
	})
}

// removeEmptyFanOut deletes the two-character folders that no longer hold
// anything. It never touches a folder with content.
func (c *OpaqueConverter) removeEmptyFanOut() error {
	ents, err := os.ReadDir(c.v.root)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() || len(e.Name()) != 2 || !validID(e.Name()+strings.Repeat("0", 30)) {
			continue
		}
		// os.Remove refuses a folder that is not empty.
		_ = os.Remove(filepath.Join(c.v.root, e.Name()))
	}
	return nil
}

// pruneEmptyParents removes the plain folders a converted note leaves empty,
// up to (never including) the vault root: a folder name is a name too.
// Folders that must exist stay in the index and are recreated on decrypt.
func (c *OpaqueConverter) pruneEmptyParents(dir string) {
	root, err := filepath.EvalSymlinks(c.v.root)
	if err != nil {
		return
	}
	for dir != root && strings.HasPrefix(dir, root+string(filepath.Separator)) {
		if err := os.Remove(dir); err != nil { // not empty, or not removable
			return
		}
		dir = filepath.Dir(dir)
	}
}

// sweepStore removes what a conversion left in the store that the run in
// memory no longer knows about: a run that was killed after the local files
// changed but before the store keys of the replaced forms were removed (the
// list is not persisted), or after an object was put but before its file
// appeared. It lists the vault prefix once.
//
//   - Encrypt: an id keyed object the index does not know is an object put
//     for a file that never arrived; a name keyed object whose note the index
//     knows, with no plain file left, is the plaintext of a converted note.
//   - Decrypt: an id keyed object with no file and no index entry belongs to
//     a note that is plain again.
//
// Objects of notes still to convert are never touched.
func (c *OpaqueConverter) sweepStore(encrypt bool) error {
	rm := c.v.remote
	if rm == nil {
		return nil
	}
	if err := rm.use(); err != nil {
		return err
	}
	prefix := rm.Keys.VaultPrefix()
	var del []string
	err := rm.list(prefix, func(it objstore.Info) error {
		rel, ok := localRel(strings.TrimPrefix(it.Key, prefix))
		if !ok {
			return nil
		}
		m := opaqueObject.FindStringSubmatch(rel)
		if m != nil && strings.HasPrefix(m[2], m[1]) {
			id := m[2]
			_, indexed := c.idx.PathOf(id)
			_, onDisk := os.Stat(filepath.Join(c.v.root, FileFor(id)))
			if !indexed && (encrypt || onDisk != nil) {
				del = append(del, it.Key)
			}
			return nil
		}
		if !encrypt {
			return nil
		}
		if _, known := c.idx.Lookup(rel); known && !c.v.legacyExists(rel) {
			del = append(del, it.Key)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, key := range del {
		if err := rm.del(key); err != nil {
			return err
		}
	}
	return nil
}
