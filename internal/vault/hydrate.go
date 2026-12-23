package vault

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// Reading back from the object store (ADR 0007, #248). The vault directory
// is a cache of the store: a missing file is fetched on first read, and a
// whole cold disk is filled by Hydrate. Nothing here ever writes to the
// store, and a warm cache never contacts it.

// HydrateResult counts what a hydration did. Rejected objects had a key that
// does not map onto a safe vault path; they are left in the store untouched.
type HydrateResult struct {
	Fetched  int
	Skipped  int // already in the cache
	Rejected int
	// Opaque reports that the store holds notes in the opaque layout.
	Opaque bool
}

var opaqueObject = regexp.MustCompile(`^([0-9a-f]{2})/([0-9a-f]{32})$`)

// IsOpaqueObject reports whether rel, a vault-relative path, is the file of a
// note of the opaque layout: <ab>/<id> with id starting with ab. It is the
// shape Hydrate restores; whoever copies a vault by file must use the same one.
func IsOpaqueObject(rel string) bool {
	m := opaqueObject.FindStringSubmatch(rel)
	return m != nil && strings.HasPrefix(m[2], m[1])
}

// cacheWrite stores fetched bytes in the cache atomically: a temp file in
// the target directory, then a rename. No failure leaves a partial file that
// looks valid.
func cacheWrite(abs string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), "."+filepath.Base(abs)+".tmp.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(name, abs)
}

// localRel maps the part of a note key after the vault prefix to the
// vault-relative path it stands for: every segment is percent-decoded, and
// the result must already be a clean vault path, so a key can never reach
// outside the vault or name a different file than it says.
func localRel(keyRel string) (string, bool) {
	segs := strings.Split(keyRel, "/")
	for i, s := range segs {
		d, err := url.PathUnescape(s)
		// A segment starting with a dot is never a note: it would be a manifest,
		// a state directory or a hidden file the store must not plant.
		if err != nil || d == "" || strings.HasPrefix(d, ".") || strings.ContainsAny(d, "/\\\x00") {
			return "", false
		}
		segs[i] = d
	}
	joined := strings.Join(segs, "/")
	clean, err := Rel(joined)
	if err != nil || clean != joined {
		return "", false
	}
	return clean, true
}

// Hydrate fills the cache from the store: it lists the notebook's note
// objects page by page and fetches the ones the cache lacks. Files already
// there are left alone (a warm run makes no fetch). A failure stops the run
// and returns what was done so far; the next run finishes the rest. With no
// remote it does nothing.
//
// In the opaque layout the objects come back under their ids and an empty
// manifest marks the layout, so that the next unlock rebuilds the name index
// from the sealed headers.
func (v *Vault) Hydrate() (HydrateResult, error) {
	var res HydrateResult
	rm := v.remote
	if rm == nil {
		return res, nil
	}
	if err := rm.use(); err != nil {
		return res, err
	}
	prefix := rm.Keys.VaultPrefix()
	err := rm.list(prefix, func(it objstore.Info) error {
		rel, ok := localRel(strings.TrimPrefix(it.Key, prefix))
		if !ok {
			res.Rejected++
			report(slog.LevelWarn, "vault: hydrate skipped an object with an unusable key")
			return nil
		}
		if IsOpaqueObject(rel) {
			res.Opaque = true
			// The layout is marked before the first object lands, so a run that
			// stops halfway still leaves an opaque notebook, never a plain
			// one full of id files.
			if err := markOpaque(v.root); err != nil {
				return err
			}
		}
		// The write lock of the path is held across the check, the fetch and
		// the rename. In the plain layout that is the note's own lock, so a
		// concurrent write cannot be overwritten by an older store copy. In
		// the opaque layout the path is the id file, which no write to a name
		// takes; a write puts to the store before it touches the disk, so the
		// fetch sees it or the write lands on the file afterwards.
		mu := v.stripe(rel)
		mu.Lock()
		defer mu.Unlock()
		parent, err := v.resolveParent(rel)
		if err != nil {
			// Local content in the way (a file where a folder must go, a
			// folder where a note must go) concerns this object only: it is
			// left in the store and the rest of the run goes on.
			res.Rejected++
			report(slog.LevelWarn, "vault: hydrate skipped an object that conflicts with local content")
			return nil
		}
		abs := filepath.Join(parent, path.Base(rel))
		if fi, err := os.Lstat(abs); err == nil {
			if fi.IsDir() {
				res.Rejected++
				report(slog.LevelWarn, "vault: hydrate skipped an object that conflicts with local content")
				return nil
			}
			res.Skipped++
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		b, err := rm.get(it.Key)
		if errors.Is(err, objstore.ErrNotFound) {
			return nil // deleted since it was listed
		}
		if err != nil {
			return err
		}
		if err := cacheWrite(abs, b); err != nil {
			return err
		}
		res.Fetched++
		return nil
	})
	if err != nil {
		return res, err
	}
	report(slog.LevelInfo, "vault: hydrated from the object store",
		"fetched", res.Fetched, "skipped", res.Skipped, "rejected", res.Rejected)
	return res, nil
}

// markOpaque records the opaque layout with an empty manifest, which the next
// unlock replaces by an index rebuilt from the sealed headers.
//
// It never follows a link: whatever already sits at the manifest's name (a
// dangling or live symlink, a folder) is an error, and the empty file goes in
// through a temp file and a rename, which replaces a name and never writes
// through it.
func markOpaque(root string) error {
	manifest := filepath.Join(root, ManifestFile)
	switch fi, err := os.Lstat(manifest); {
	case err == nil && fi.Mode().IsRegular():
		return nil
	case err == nil:
		return errManifestNotFile
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return err
	}
	tmp := manifest + ".tmp"
	_ = os.Remove(tmp)
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, manifest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

var errManifestNotFile = errors.New("vault: the manifest is not a plain file")

// Hydrate fills the trash directory from the store: every entry and its
// record that the directory lacks.
func (t *Trash) Hydrate() (HydrateResult, error) {
	var res HydrateResult
	rm := t.vault.remote
	if rm == nil {
		return res, nil
	}
	if err := rm.use(); err != nil {
		return res, err
	}
	prefix := rm.Keys.TrashPrefix()
	err := rm.list(prefix, func(it objstore.Info) error {
		seg, err := url.PathUnescape(strings.TrimPrefix(it.Key, prefix))
		base := strings.TrimSuffix(seg, ".json")
		if err != nil || seg == "" || seg != path.Base(seg) || strings.ContainsAny(seg, "\\\x00") || !trashName(base) {
			res.Rejected++
			report(slog.LevelWarn, "vault: trash hydrate skipped an object with an unusable key")
			return nil
		}
		abs := filepath.Join(t.dir, seg)
		if _, err := os.Lstat(abs); err == nil {
			res.Skipped++
			return nil
		} else if !os.IsNotExist(err) {
			return err
		}
		b, err := rm.get(it.Key)
		if errors.Is(err, objstore.ErrNotFound) {
			return nil // deleted since it was listed
		}
		if err != nil {
			return err
		}
		if err := cacheWrite(abs, b); err != nil {
			return err
		}
		res.Fetched++
		return nil
	})
	if err != nil {
		return res, err
	}
	report(slog.LevelInfo, "vault: trash hydrated from the object store",
		"fetched", res.Fetched, "skipped", res.Skipped, "rejected", res.Rejected)
	return res, nil
}

// refill fetches one note into the cache and returns its absolute path. A
// note the store lacks is ErrNotFound; in the opaque layout the store is keyed
// by id, so a note the name index does not know cannot be found. With damaged
// set the cached file is replaced, unless a concurrent write already made it
// readable again.
func (v *Vault) refill(clean string, idx *NameIndex, damaged bool) (string, error) {
	mu := v.stripe(clean)
	mu.Lock()
	defer mu.Unlock()
	return v.refillHeld(clean, idx, damaged)
}

// refillHeld is refill for a caller that already holds the stripe of clean
// (an opaque rename holds those of all the notes it moves).
func (v *Vault) refillHeld(clean string, idx *NameIndex, damaged bool) (string, error) {
	rm := v.remote
	id, rel := "", clean
	if idx != nil {
		var ok bool
		if id, ok = idx.Lookup(clean); !ok {
			return "", ErrNotFound
		}
		rel = FileFor(id)
	}
	key, err := rm.noteKey(clean, id)
	if err != nil {
		return "", err
	}
	parent, err := v.resolveParent(rel)
	if err != nil {
		return "", err
	}
	abs := filepath.Join(parent, path.Base(rel))
	// Under the lock the file may have appeared (a write) or been repaired.
	if _, err := os.Lstat(abs); err == nil {
		if !damaged {
			return abs, nil
		}
		if _, err := v.ReadFile(abs); !unusable(err) {
			return abs, nil
		}
	}
	b, err := rm.get(key)
	if err != nil {
		if errors.Is(err, objstore.ErrNotFound) {
			return "", ErrNotFound
		}
		return "", err
	}
	if err := cacheWrite(abs, b); err != nil {
		return "", err
	}
	return abs, nil
}

// markerDone reports whether the completion marker at path exists.
func markerDone(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func writeMarker(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte("complete\n"), 0o600)
}

// WarmFromRemote fills the cache from the store once: when the vault marker
// is absent it hydrates and, only if that finished, writes the marker. A
// failure is returned, so the caller never mistakes an unreachable store for
// an empty notebook; with no marker written the next call tries again. A
// notebook whose cache is already complete makes no request.
func (v *Vault) WarmFromRemote() error {
	rm := v.remote
	if rm == nil || rm.VaultMarker == "" || markerDone(rm.VaultMarker) {
		return nil
	}
	if _, err := v.Hydrate(); err != nil {
		return err
	}
	return writeMarker(rm.VaultMarker)
}

// WarmFromRemote is the same for the trash directory.
func (t *Trash) WarmFromRemote() error {
	rm := t.vault.remote
	if rm == nil || rm.TrashMarker == "" || markerDone(rm.TrashMarker) {
		return nil
	}
	if _, err := t.Hydrate(); err != nil {
		return err
	}
	return writeMarker(rm.TrashMarker)
}

// unusable reports whether a read error means the cached bytes are damaged
// (rather than the notebook being locked or the file absent).
func unusable(err error) bool {
	return err != nil && !errors.Is(err, crypt.ErrLocked) && !os.IsNotExist(err)
}

// LocalRel is localRel for a copy that is not a hydration (the move back to
// disk, #359): the vault-relative path a note key stands for, or false when
// the key could name anything but a clean path inside the vault.
func LocalRel(keyRel string) (string, bool) { return localRel(keyRel) }

// MarkOpaque records the opaque layout in a vault root that has none yet, as
// Hydrate does before the first sealed object lands.
func MarkOpaque(root string) error { return markOpaque(root) }
