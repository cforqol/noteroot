package vault

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"noteroot/internal/objstore"
)

// Reconcile of the object store with the cache (#275). A failed delete after
// a rename, a trash move or a restore, a restore that failed locally and a
// conversion leave objects in the store that no note refers to. The pass
// removes them and never anything else:
//
//   - An object is referenced when the cache holds the file it stands for (a
//     note, a sealed id file, a trash entry or its record). Referenced
//     objects are never touched, whatever the listing says.
//   - An unreferenced object is removed only when its bytes are held by a
//     referenced local file (the renamed note, the trashed copy, the restored
//     note): nothing is lost with it. One with no copy anywhere is kept and
//     counted, because a file removed from the cache outside the server must
//     not take the only copy with it.
//   - In an opaque notebook an object keyed by a note name is the plaintext
//     of a note that now lives under an id: it goes when the name index knows
//     the note, and stays when it does not.
//   - An object younger than the grace period is never judged: a write, a
//     rename, a trash move or a restore puts its object before the local file
//     changes, and the pass must not mistake that window for an orphan.
//   - In an opaque notebook the sealed header in the store is the source of
//     truth for a note's name: an index entry that lags behind it (a process
//     died between the header put and the index save of a rename) is brought
//     to the header's name before anything is judged (#300).
//   - Each vault object is judged again under the write lock of its path,
//     right before its delete, so a write or rename of that path cannot be
//     in its window. The copy is read again too.
//
// The pass needs a complete cache (both markers), makes only independent
// deletes (a kill part way leaves the rest for the next run) and logs counts.

// ErrCacheIncomplete is returned when the cache was never filled completely:
// then "no local file" proves nothing and no object may be judged.
var ErrCacheIncomplete = errors.New("vault: the cache is not complete")

// ReconcileResult counts what a pass did.
type ReconcileResult struct {
	Referenced int // objects the cache refers to
	Deleted    int // unreferenced objects removed
	Kept       int // unreferenced objects left because no copy exists elsewhere
	Failed     int // removals or reads that failed; the next run tries again
	Recent     int // unreferenced objects younger than the grace period, judged by a later run
	Aligned    int // notes whose name index entry was brought to the name in the store header
}

// DefaultReconcileGrace is the age an object must have before the pass may
// remove it: far above the longest store call of any write, so a put in
// flight is never taken for a leftover.
const DefaultReconcileGrace = 10 * time.Minute

// recon carries the state of one pass.
type recon struct {
	t      *Trash
	v      *Vault
	rm     *boundRemote
	idx    *NameIndex
	locals map[int64][]string // size -> referenced local files, for the copy test
	hashes map[string][32]byte
	grace  time.Duration
	res    ReconcileResult
}

// vaultDel is a vault object to remove, with what is rechecked under lock.
type vaultDel struct {
	it    objstore.Info
	rel   string
	named bool // judged by the name index, not by a copy
}

// Reconcile runs the pass for the notebook this trash belongs to (vault and
// trash prefixes). Objects younger than grace are left for a later run. Without
// a remote it does nothing.
func (t *Trash) Reconcile(grace time.Duration) (ReconcileResult, error) {
	v := t.vault
	rm := v.remote
	if rm == nil {
		return ReconcileResult{}, nil
	}
	if rm.VaultMarker == "" || rm.TrashMarker == "" || !markerDone(rm.VaultMarker) || !markerDone(rm.TrashMarker) {
		return ReconcileResult{}, ErrCacheIncomplete
	}
	if err := rm.use(); err != nil {
		return ReconcileResult{}, err
	}
	idx, err := v.index()
	if err != nil {
		return ReconcileResult{}, err
	}
	r := &recon{t: t, v: v, rm: rm, idx: idx, hashes: map[string][32]byte{}, grace: grace}
	r.alignHeaders()
	if err := r.indexLocals(); err != nil {
		return r.res, err
	}
	del, err := r.vaultCandidates()
	if err != nil {
		return r.res, err
	}
	trashDel, err := r.trashCandidates()
	if err != nil {
		return r.res, err
	}
	for _, d := range del {
		r.removeVault(d)
	}
	for _, grp := range trashDel {
		r.removeTrash(grp)
	}
	report(slog.LevelInfo, "vault: reconciled with the object store",
		"referenced", r.res.Referenced, "deleted", r.res.Deleted, "kept", r.res.Kept, "recent", r.res.Recent, "failed", r.res.Failed)
	return r.res, nil
}

// indexLocals lists the referenced local files by size, for the copy test.
func (r *recon) indexLocals() error {
	r.locals = map[int64][]string{}
	add := func(abs string, d fs.DirEntry) {
		if fi, err := d.Info(); err == nil && fi.Mode().IsRegular() {
			r.locals[fi.Size()] = append(r.locals[fi.Size()], abs)
		}
	}
	err := filepath.WalkDir(r.v.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			if abs == r.v.root {
				return err
			}
			return nil
		}
		if abs == r.v.root {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			add(abs, d)
		}
		return nil
	})
	if err != nil {
		return err
	}
	ents, err := os.ReadDir(r.t.dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range ents {
		if !e.IsDir() && !strings.HasSuffix(e.Name(), ".json") {
			add(filepath.Join(r.t.dir, e.Name()), e)
		}
	}
	return nil
}

func (r *recon) sum(abs string, fresh bool) ([32]byte, bool) {
	if h, ok := r.hashes[abs]; ok && !fresh {
		return h, true
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		return [32]byte{}, false
	}
	h := sha256.Sum256(b)
	r.hashes[abs] = h
	return h, true
}

// hasCopy reports whether a referenced local file holds exactly the bytes of
// the object. A read failure counts as no copy: the object stays.
func (r *recon) hasCopy(it objstore.Info, fresh bool) bool {
	files := r.locals[it.Size]
	if len(files) == 0 {
		return false
	}
	b, err := r.rm.get(it.Key)
	if err != nil {
		r.res.Failed++
		return false
	}
	h := sha256.Sum256(b)
	for _, abs := range files {
		if lh, ok := r.sum(abs, fresh); ok && bytes.Equal(lh[:], h[:]) {
			return true
		}
	}
	return false
}

func exists(abs string) bool {
	_, err := os.Lstat(abs)
	return err == nil
}

// recent reports an object too young to judge. An unknown age counts as young.
func (r *recon) recent(it objstore.Info) bool {
	return it.ModTime.IsZero() || time.Since(it.ModTime) < r.grace
}

// vaultCandidates lists the vault prefix and returns the objects to remove.
func (r *recon) vaultCandidates() ([]vaultDel, error) {
	prefix := r.rm.Keys.VaultPrefix()
	var del []vaultDel
	err := r.rm.list(prefix, func(it objstore.Info) error {
		rel, ok := localRel(strings.TrimPrefix(it.Key, prefix))
		if !ok {
			return nil // not a key the vault writes: not ours to judge
		}
		if exists(filepath.Join(r.v.root, filepath.FromSlash(rel))) {
			r.res.Referenced++
			return nil
		}
		if r.recent(it) {
			r.res.Recent++
			return nil
		}
		m := opaqueObject.FindStringSubmatch(rel)
		isID := m != nil && strings.HasPrefix(m[2], m[1])
		switch {
		case !isID && r.idx != nil:
			if _, known := r.idx.Lookup(rel); known {
				del = append(del, vaultDel{it: it, rel: rel, named: true})
			} else {
				r.res.Kept++
			}
		case r.hasCopy(it, false):
			del = append(del, vaultDel{it: it, rel: rel})
		default:
			r.res.Kept++
		}
		return nil
	})
	return del, err
}

// trashGroup is one trash entry in the store: its object and its record.
type trashGroup struct {
	name     string
	obj, rec bool
	objInfo  objstore.Info
	recInfo  objstore.Info
}

// trashCandidates lists the trash prefix and returns the entries to remove.
func (r *recon) trashCandidates() ([]trashGroup, error) {
	prefix := r.rm.Keys.TrashPrefix()
	groups := map[string]*trashGroup{}
	err := r.rm.list(prefix, func(it objstore.Info) error {
		seg := strings.TrimPrefix(it.Key, prefix)
		name := strings.TrimSuffix(seg, ".json")
		if !trashName(name) || strings.ContainsAny(seg, "/\\") {
			return nil
		}
		g := groups[name]
		if g == nil {
			g = &trashGroup{name: name}
			groups[name] = g
		}
		if strings.HasSuffix(seg, ".json") {
			g.rec, g.recInfo = true, it
		} else {
			g.obj, g.objInfo = true, it
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(groups))
	for n := range groups {
		names = append(names, n)
	}
	sort.Strings(names)
	var del []trashGroup
	for _, n := range names {
		g := groups[n]
		localObj := exists(filepath.Join(r.t.dir, n))
		localRec := exists(filepath.Join(r.t.dir, n+".json"))
		if localObj || localRec {
			r.res.Referenced++
			continue
		}
		if (g.obj && r.recent(g.objInfo)) || (g.rec && r.recent(g.recInfo)) {
			r.res.Recent++
			continue
		}
		if g.obj && !r.hasCopy(g.objInfo, false) {
			r.res.Kept++
			continue
		}
		del = append(del, *g)
	}
	return del, nil
}

// removeVault judges the object again under the write lock of its path and
// removes it only if it is still unreferenced and still has its copy.
func (r *recon) removeVault(d vaultDel) {
	mu := r.v.stripe(d.rel)
	mu.Lock()
	defer mu.Unlock()
	if exists(filepath.Join(r.v.root, filepath.FromSlash(d.rel))) {
		r.res.Referenced++
		return
	}
	if d.named {
		if _, known := r.idx.Lookup(d.rel); !known {
			r.res.Kept++
			return
		}
	} else if !r.hasCopy(d.it, true) {
		r.res.Kept++
		return
	}
	r.remove(d.it.Key)
}

func (r *recon) remove(key string) {
	if err := r.rm.del(key); err != nil {
		r.res.Failed++
		return
	}
	r.res.Deleted++
}

// removeTrash removes the record first and the object second, as delTrash
// does, so an interrupted run never leaves a record without its object.
func (r *recon) removeTrash(g trashGroup) {
	if exists(filepath.Join(r.t.dir, g.name)) || exists(filepath.Join(r.t.dir, g.name+".json")) {
		r.res.Referenced++ // the entry came back since the listing
		return
	}
	if g.obj && !r.hasCopy(g.objInfo, true) {
		r.res.Kept++
		return
	}
	if g.rec {
		rk, err := r.rm.Keys.TrashRecord(g.name)
		if err != nil {
			r.res.Failed++
			return
		}
		if err := r.rm.del(rk); err != nil {
			r.res.Failed++
			return
		}
		r.res.Deleted++
	}
	if g.obj {
		ok, err := r.rm.Keys.TrashObject(g.name)
		if err != nil {
			r.res.Failed++
			return
		}
		r.remove(ok)
	}
}
