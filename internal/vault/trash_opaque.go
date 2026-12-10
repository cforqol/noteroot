package vault

import (
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"noteroot/internal/crypt"
)

// Trash in the opaque layout (ADR 0006, #215). A trashed note keeps its id:
// the file moves from vault/ab/<id> to trash/<id> and its record, which
// holds the original path, is a sealed trash/<id>.json. The API name of
// the entry is the id, so neither the disk nor a listing key reveals a
// note name. Restoring moves the file back under the same id and adopts it
// into the name index again.

// readSidecar reads a trash record, opening it when it is sealed.
func (t *Trash) readSidecar(p string) (TrashEntry, error) {
	var e TrashEntry
	b, err := os.ReadFile(p)
	if err != nil {
		return e, err
	}
	if crypt.IsEncrypted(b) {
		k, err := t.vault.state().Require()
		if err != nil {
			return e, err
		}
		defer k.Zero()
		if b, err = crypt.Open(k, b); err != nil {
			return e, err
		}
	}
	err = json.Unmarshal(b, &e)
	return e, err
}

// writeSidecarSealed stores a trash record sealed under k.
func writeSidecarSealed(p string, e TrashEntry, k crypt.Key) error {
	ct, err := sealSidecar(e, k)
	if err != nil {
		return err
	}
	return os.WriteFile(p, ct, 0o600)
}

// sealSidecar is the sealed record writeSidecarSealed stores.
func sealSidecar(e TrashEntry, k crypt.Key) ([]byte, error) {
	b, err := json.Marshal(e)
	if err != nil {
		return nil, err
	}
	return crypt.SealMeta(k, b, crypt.Meta{MTime: time.Now()})
}

// putOpaque trashes a note or folder the name index knows. handled is false
// when the index knows nothing at that path, so the caller can try the
// plain layout.
func (t *Trash) putOpaque(idx *NameIndex, clean string, opts WriteOpts) (out []TrashEntry, handled bool, err error) {
	if id, ok := idx.Lookup(clean); ok {
		if opts.BaseSha != "" {
			abs, err := t.vault.resolve(FileFor(id))
			if err != nil {
				return nil, true, err
			}
			cur, err := t.vault.ReadFile(abs)
			if errors.Is(err, crypt.ErrLocked) {
				return nil, true, err
			}
			if err != nil || shaHex(cur) != opts.BaseSha {
				return nil, true, ErrConflict
			}
		}
		e, err := t.moveOpaque(idx, id, clean, opts.Actor)
		if err != nil {
			return nil, true, err
		}
		return []TrashEntry{e}, true, nil
	}
	if !idx.IsDir(clean) {
		return nil, false, nil
	}
	for _, p := range notesUnder(idx, clean) {
		id, _ := idx.Lookup(p)
		e, err := t.moveOpaque(idx, id, p, opts.Actor)
		if err != nil {
			return out, true, err
		}
		out = append(out, e)
	}
	// Plain notes a conversion has not reached, under the same folder.
	if t.vault.legacyExists(clean) {
		root, err := filepath.EvalSymlinks(t.vault.root)
		if err != nil {
			return out, true, err
		}
		if abs, err := t.vault.resolve(clean); err == nil {
			more, err := t.putDir(root, abs, clean, opts.Actor)
			if err != nil && !errors.Is(err, ErrNotFound) {
				return out, true, err
			}
			out = append(out, more...)
		}
	}
	if len(out) == 0 {
		return nil, true, ErrNotFound
	}
	return out, true, nil
}

// moveOpaque moves one indexed note into the trash under its own id.
func (t *Trash) moveOpaque(idx *NameIndex, id, rel, actor string) (TrashEntry, error) {
	k, err := t.vault.state().Require()
	if err != nil {
		return TrashEntry{}, err
	}
	defer k.Zero()
	src, err := t.vault.resolve(FileFor(id))
	if err != nil {
		return TrashEntry{}, err
	}
	fi, err := os.Stat(src)
	if err != nil {
		return TrashEntry{}, err
	}
	size, _ := t.vault.plainStat(src, fi)
	sum, err := t.shaFile(src)
	if err != nil {
		return TrashEntry{}, err
	}
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return TrashEntry{}, err
	}
	e := TrashEntry{Name: id, OrigPath: rel, Actor: actor, Sha: sum, Size: size, DeletedAt: time.Now()}
	dst := filepath.Join(t.dir, id)
	release, ok, err := reserveTrash(dst)
	if err != nil {
		return TrashEntry{}, err
	}
	if !ok {
		return TrashEntry{}, ErrConflict
	}
	defer release()
	ct, err := sealSidecar(e, k)
	if err != nil {
		return TrashEntry{}, err
	}
	if rm := t.vault.remote; rm != nil {
		if err := rm.trashAwayOpaque(src, id, ct); err != nil {
			return TrashEntry{}, err
		}
	}
	if err := os.Rename(src, dst); err != nil {
		return TrashEntry{}, err
	}
	if err := os.WriteFile(dst+".json", ct, 0o600); err != nil {
		rollbackRename(dst, src, "trash: sidecar write failed")
		return TrashEntry{}, err
	}
	idx.Remove(rel)
	if err := idx.Save(); err != nil {
		_ = idx.Adopt(id, rel)
		rollbackRename(dst, src, "trash: manifest save failed")
		removeSidecar(dst + ".json")
		return TrashEntry{}, err
	}
	return e, nil
}

// restoreOpaque moves a trashed opaque note back under its id and its
// original path.
func (t *Trash) restoreOpaque(name, src string, e TrashEntry) (string, error) {
	idx, err := t.vault.index()
	if err != nil {
		return "", err
	}
	if idx == nil {
		return "", errors.New("trash: opaque entry in a vault without the opaque layout")
	}
	clean, err := Rel(e.OrigPath)
	if err != nil {
		return "", errors.New("no origin recorded")
	}
	mu := t.vault.stripe(clean)
	mu.Lock()
	defer mu.Unlock()
	occupied := func() bool {
		_, note := idx.Lookup(clean)
		return note || idx.IsDir(clean) || t.vault.legacyExists(clean)
	}
	if occupied() {
		return "", ErrOccupied
	}
	parent, err := t.vault.resolveParent(FileFor(name))
	if err != nil {
		return "", err
	}
	dst := filepath.Join(parent, name)
	if _, err := os.Lstat(dst); err == nil {
		return "", ErrConflict
	}
	if rm := t.vault.remote; rm != nil {
		if err := rm.restoreBack(src, clean, name); err != nil {
			return "", err
		}
	}
	if err := idx.Adopt(name, clean); err != nil {
		if errors.Is(err, ErrConflict) {
			return "", ErrOccupied
		}
		return "", err
	}
	if err := os.Rename(src, dst); err != nil {
		idx.Remove(clean)
		return "", err
	}
	if err := idx.Save(); err != nil {
		idx.Remove(clean)
		rollbackRename(dst, src, "trash: manifest save failed on restore")
		return "", err
	}
	removeSidecar(src + ".json")
	if rm := t.vault.remote; rm != nil {
		rm.restoreDone(name)
	}
	report(slog.LevelDebug, "trash: note restored", "id", name)
	return clean, nil
}
