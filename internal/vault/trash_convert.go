package vault

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"noteroot/internal/crypt"
)

// Conversion of trash entries between the plain-named form
// (<path with / as _>.md and a plain JSON record) and the opaque form
// (<id> and a sealed <id>.json), for enable and decrypt (ADR 0006, #216).
// Both directions copy first and remove the old entry last, and recognise
// the twin a crash may have left, so a retry never lists a note twice.

func sameRecord(a, b TrashEntry) bool {
	return a.Sha != "" && a.Sha == b.Sha && a.OrigPath == b.OrigPath && a.DeletedAt.Equal(b.DeletedAt)
}

// twin finds an entry in the other form with the same record.
func (t *Trash) twin(e TrashEntry, opaque bool) (string, bool) {
	ents, err := os.ReadDir(t.dir)
	if err != nil {
		return "", false
	}
	for _, f := range ents {
		n := f.Name()
		if f.IsDir() || strings.HasSuffix(n, ".json") || validID(n) != opaque {
			continue
		}
		if !opaque && !strings.HasSuffix(n, ".md") {
			continue
		}
		rec, err := t.readSidecar(filepath.Join(t.dir, n+".json"))
		if err == nil && sameRecord(rec, e) {
			return n, true
		}
	}
	return "", false
}

// stream copies a trash file (sealed or plain) through w and returns its
// mtime: the sealed one if there is one, else the disk's.
func (t *Trash) open(src string, k crypt.Key) (io.Reader, *os.File, time.Time, error) {
	f, err := os.Open(src)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, time.Time{}, err
	}
	mtime := fi.ModTime()
	var hdr [6]byte
	n, _ := io.ReadFull(f, hdr[:])
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		_ = f.Close()
		return nil, nil, time.Time{}, err
	}
	if !crypt.IsEncrypted(hdr[:n]) {
		return f, f, mtime, nil
	}
	r, err := crypt.NewReader(f, k)
	if err != nil {
		_ = f.Close()
		return nil, nil, time.Time{}, err
	}
	if m := r.Meta().MTime; !m.IsZero() {
		mtime = m
	}
	return r, f, mtime, nil
}

func (t *Trash) writeConverted(dst string, in io.Reader, finish func(*os.File) error) error {
	tmp, err := os.CreateTemp(t.dir, ".conv.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	err = finish(tmp)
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
		return err
	}
	return os.Rename(name, dst)
}

// EncryptEntry converts one plain-named trash entry to the opaque form.
func (t *Trash) EncryptEntry(name string) (bool, error) {
	if !validName(name) {
		return false, errors.New("invalid trash name")
	}
	k, err := t.vault.state().Require()
	if err != nil {
		return false, err
	}
	defer k.Zero()
	if validID(name) {
		return false, nil
	}
	src := filepath.Join(t.dir, name)
	in, f, mtime, err := t.open(src, k)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	var e TrashEntry
	if _, err := os.Stat(src + ".json"); err == nil {
		if e, err = t.readSidecar(src + ".json"); err != nil {
			return false, err
		}
	} else {
		e = TrashEntry{DeletedAt: mtime}
	}
	if twin, ok := t.twin(e, true); ok && twin != "" {
		// A crash left both forms: make sure the new one is in the store, then
		// drop the old one there before it goes locally.
		if err := t.storeEntry(twin); err != nil {
			return false, err
		}
		if err := t.dropEntry(name); err != nil {
			return false, err
		}
		removeSidecar(src + ".json")
		return true, os.Remove(src)
	}
	trashMoveMu.Lock()
	defer trashMoveMu.Unlock()
	id := NewID()
	dst := filepath.Join(t.dir, id)
	err = t.writeConverted(dst, in, func(tmp *os.File) error {
		w, err := crypt.NewWriterMeta(tmp, k, crypt.Meta{Path: e.OrigPath, MTime: mtime})
		if err != nil {
			return err
		}
		if _, err := io.Copy(w, in); err != nil {
			return err
		}
		return w.Close()
	})
	if err != nil {
		return false, err
	}
	_ = os.Chtimes(dst, crypt.NormalizedTime, crypt.NormalizedTime)
	e.Name = id
	if err := writeSidecarSealed(dst+".json", e, k); err != nil {
		_ = os.Remove(dst)
		return false, err
	}
	// A failure of either store step keeps both local forms: the retry finds
	// the twin and finishes with the same new name, so no store object is
	// left behind under a name nothing refers to.
	if err := t.storeEntry(id); err != nil {
		return false, err
	}
	if err := t.dropEntry(name); err != nil {
		return false, err
	}
	removeSidecar(src + ".json")
	return true, os.Remove(src)
}

// DecryptEntry converts one opaque trash entry back to the plain-named form.
func (t *Trash) DecryptEntry(name string) (bool, error) {
	if !validName(name) {
		return false, errors.New("invalid trash name")
	}
	k, err := t.vault.state().Require()
	if err != nil {
		return false, err
	}
	defer k.Zero()
	if !validID(name) {
		return false, nil
	}
	src := filepath.Join(t.dir, name)
	var e TrashEntry
	if _, err := os.Stat(src + ".json"); err == nil {
		if e, err = t.readSidecar(src + ".json"); err != nil {
			return false, err
		}
	}
	if twin, ok := t.twin(e, false); ok && twin != "" {
		if err := t.storeEntry(twin); err != nil {
			return false, err
		}
		if err := t.dropEntry(name); err != nil {
			return false, err
		}
		removeSidecar(src + ".json")
		return true, os.Remove(src)
	}
	in, f, mtime, err := t.open(src, k)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()

	base := strings.ReplaceAll(e.OrigPath, "/", "_")
	if base == "" {
		base = name + ".md"
	}
	trashMoveMu.Lock()
	defer trashMoveMu.Unlock()
	plain := base
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(t.dir, plain)); os.IsNotExist(err) {
			break
		} else if err != nil {
			return false, err
		}
		plain = fmt.Sprintf("%s-%s", base, strconv.Itoa(i))
	}
	dst := filepath.Join(t.dir, plain)
	err = t.writeConverted(dst, in, func(tmp *os.File) error {
		_, err := io.Copy(tmp, in)
		return err
	})
	if err != nil {
		return false, err
	}
	if err := os.Chtimes(dst, mtime, mtime); err != nil {
		return false, err
	}
	e.Name = plain
	if err := writeSidecar(dst+".json", e); err != nil {
		_ = os.Remove(dst)
		return false, err
	}
	// A failure of either store step keeps both local forms: the retry finds
	// the twin and finishes with the same new name, so no store object is
	// left behind under a name nothing refers to.
	if err := t.storeEntry(plain); err != nil {
		return false, err
	}
	if err := t.dropEntry(name); err != nil {
		return false, err
	}
	removeSidecar(src + ".json")
	return true, os.Remove(src)
}

// storeEntry puts a local trash entry (object and record, as they are on
// disk) into the store. Without a remote it does nothing.
func (t *Trash) storeEntry(name string) error {
	rm := t.vault.remote
	if rm == nil {
		return nil
	}
	obj, err := os.ReadFile(filepath.Join(t.dir, name))
	if err != nil {
		return err
	}
	rec, err := os.ReadFile(filepath.Join(t.dir, name+".json"))
	if err != nil {
		return err
	}
	return rm.putTrash(name, obj, rec)
}

// dropEntry removes a trash entry from the store.
func (t *Trash) dropEntry(name string) error {
	if rm := t.vault.remote; rm != nil {
		return rm.delTrash(name)
	}
	return nil
}
