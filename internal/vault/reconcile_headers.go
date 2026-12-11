package vault

import (
	"errors"
	"log/slog"
	"strings"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// alignHeaders brings the name index to the names the sealed headers in the
// store carry (#300). An opaque rename puts the re-sealed header first and
// saves the index second; a process that dies between the two leaves the
// header ahead. The header is the source of truth (the index is rebuildable
// from headers, ADR 0006), so the rename is completed: the index entry takes
// the header's name. Nothing is deleted and no object is written to the
// store. An object younger than the grace period is skipped: a rename in
// flight is in exactly that window. A header whose name is unusable or taken
// is left alone and counted as failed.
func (r *recon) alignHeaders() {
	if r.idx == nil {
		return
	}
	st := r.v.state()
	if st.Key == nil {
		return
	}
	defer st.Key.Zero()
	byID := map[string]objstore.Info{}
	prefix := r.rm.Keys.VaultPrefix()
	err := r.rm.list(prefix, func(it objstore.Info) error {
		rel, ok := localRel(strings.TrimPrefix(it.Key, prefix))
		if ok && !r.recent(it) {
			if m := opaqueObject.FindStringSubmatch(rel); m != nil && strings.HasPrefix(m[2], m[1]) {
				byID[m[2]] = it
			}
		}
		return nil
	})
	if err != nil {
		r.res.Failed++
		report(slog.LevelWarn, "vault: header names not checked, store listing failed", "reason", reasonOf(err))
		return
	}
	// What the pass remembers about objects the store no longer lists
	// (deleted or moved to trash) is dropped, so the memory does not grow
	// with the history of the notebook (#308).
	r.rm.headersSeen.Range(func(id, _ any) bool {
		if _, listed := byID[id.(string)]; !listed {
			r.rm.headersSeen.Delete(id)
		}
		return true
	})
	var failed, aligned int
	for _, e := range r.idx.List() {
		it, ok := byID[e.ID]
		if !ok || r.rm.headerSeen(e.ID, it) {
			continue
		}
		switch r.alignOne(e, it, st.Key) {
		case alignFailed:
			failed++
		case alignDone:
			aligned++
		}
	}
	r.res.Failed += failed
	r.res.Aligned += aligned
	if failed > 0 {
		report(slog.LevelWarn, "vault: sealed header names not aligned", "failed", failed, "aligned", aligned)
	}
	if aligned > 0 {
		report(slog.LevelInfo, "vault: name index aligned with the sealed headers", "aligned", aligned)
	}
}

// headerSeen reports whether the object is the version a pass already
// compared with the index, so its header need not be fetched again.
func (r *boundRemote) headerSeen(id string, it objstore.Info) bool {
	v, ok := r.headersSeen.Load(id)
	return ok && v.(seenObject) == seenObject{size: it.Size, mod: it.ModTime}
}

type alignResult int

const (
	alignSkipped alignResult = iota // nothing to do, or not decidable now
	alignDone                       // the index and the cache header carry the header's name
	alignFailed                     // the header's name cannot be taken
)

// alignOne compares the header of one note's object with its index entry.
// The header is read once without a lock to see whether anything is to be
// done (the common case is not, and costs no lock); only then both paths
// are locked, as Rename does, and the entry and the header are read again, so
// a rename or write in flight is neither undone nor overwritten.
func (r *recon) alignOne(e NameEntry, it objstore.Info, k *crypt.Key) alignResult {
	key, err := r.rm.noteKey("", e.ID)
	if err != nil {
		return alignSkipped
	}
	name, res := r.headerName(key, e, k)
	if res != alignDone {
		if res == alignSkipped {
			r.rm.headersSeen.Store(e.ID, seenObject{size: it.Size, mod: it.ModTime})
		}
		return res
	}
	defer r.v.lockPair(e.Path, name)()
	if cur, ok := r.idx.PathOf(e.ID); !ok || cur != e.Path {
		return alignSkipped // moved meanwhile
	}
	if again, res := r.headerName(key, e, k); res != alignDone || again != name {
		return alignSkipped // the object changed; the next pass judges it
	}
	if err := r.idx.Rename(e.Path, name); err != nil {
		return alignFailed
	}
	if err := r.idx.Save(); err != nil {
		_ = r.idx.Rename(name, e.Path)
		report(slog.LevelWarn, "vault: aligned name index not saved", "reason", reasonOf(err))
		return alignFailed
	}
	r.v.refreshHeaders(r.idx, []string{name})
	r.rm.headersSeen.Store(e.ID, seenObject{size: it.Size, mod: it.ModTime})
	return alignDone
}

// headerName reads the header of the note's object. alignDone means the
// header carries a usable name other than the entry's; alignSkipped that
// there is nothing to change (same name, no name, not a sealed file, gone);
// alignFailed that the read failed or the name cannot be used.
func (r *recon) headerName(key string, e NameEntry, k *crypt.Key) (string, alignResult) {
	meta, err := r.rm.header(key, *k)
	switch {
	case errors.Is(err, objstore.ErrNotFound), errors.Is(err, crypt.ErrNotEncrypted), errors.Is(err, crypt.ErrDecrypt), errors.Is(err, crypt.ErrVersion):
		return "", alignSkipped
	case err != nil:
		return "", alignFailed
	case meta.Path == "" || meta.Path == e.Path:
		return "", alignSkipped
	}
	if clean, err := Rel(meta.Path); err != nil || clean != meta.Path {
		return "", alignFailed
	}
	return meta.Path, alignDone
}
