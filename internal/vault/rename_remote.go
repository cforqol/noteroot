package vault

import (
	"errors"
	"log/slog"
	"os"
)

// Rename and move through the object store (#274). The order is: the new
// object is stored, then the local rename, then the old object is removed.
// A failure before the rename leaves the old state with nothing new in the
// store; a failure after it leaves only a stale old object, which is
// reported and which the reconcile of #275 removes.

// movedObjects tracks the objects one rename put under their new keys and
// the old keys that go once the local rename has happened.
type movedObjects struct {
	r      *boundRemote
	newKey []string
	oldKey []string
}

// copy stores the local file at abs under the key of dst; src is the
// note's current path. The bytes are the file as it is on disk, which is
// what a write stored. On failure everything copied so far is taken back.
func (m *movedObjects) copy(abs, src, dst string) error {
	oldK, err := m.r.noteKey(src, "")
	if err != nil {
		m.rollback()
		return err
	}
	newK, err := m.r.noteKey(dst, "")
	if err != nil {
		m.rollback()
		return err
	}
	b, err := os.ReadFile(abs)
	if err != nil {
		m.rollback()
		if os.IsNotExist(err) {
			return ErrNotFound
		}
		return err
	}
	if err := m.r.put(newK, b); err != nil {
		m.rollback()
		return err
	}
	m.newKey = append(m.newKey, newK)
	m.oldKey = append(m.oldKey, oldK)
	return nil
}

// rollback takes back the new objects after a failed rename. Best effort: a
// leftover is an orphan for the reconcile.
func (m *movedObjects) rollback() {
	if m == nil {
		return
	}
	for _, k := range m.newKey {
		m.r.drop(k)
	}
	m.newKey, m.oldKey = nil, nil
}

// retire removes the old objects after the local rename succeeded. A failure
// is logged and not returned: the rename happened, and the stale object is
// an orphan for the reconcile, never a lost note.
func (m *movedObjects) retire() {
	if m == nil {
		return
	}
	for _, k := range m.oldKey {
		if err := m.r.del(k); err != nil {
			report(slog.LevelWarn, "vault: stale object after rename", "reason", reasonOf(err))
		}
	}
	m.newKey, m.oldKey = nil, nil
}

// putResealed stores, before an opaque rename, the sealed object of each
// renamed note with its new name in the header (a rebuild of the name index
// reads the header, so the store must not bring the old name back). It
// returns an undo that puts the previous bytes back. Without a remote it
// does nothing.
func (v *Vault) putResealed(idx *NameIndex, pairs [][2]string) (func(), error) {
	noop := func() {}
	st := v.state()
	if v.remote == nil || st.Key == nil {
		return noop, nil
	}
	defer st.Key.Zero()
	type prev struct {
		key string
		b   []byte
	}
	var done []prev
	undo := func() {
		for _, p := range done {
			_ = v.remote.put(p.key, p.b)
		}
	}
	for _, pr := range pairs {
		id, ok := idx.Lookup(pr[0])
		if !ok {
			continue
		}
		abs, err := v.resolve(FileFor(id))
		if errors.Is(err, ErrNotFound) {
			// Only in the store: fetch the sealed file into the cache first.
			abs, err = v.refillHeld(pr[0], idx, false) // the caller holds the stripe
		}
		if err != nil {
			undo()
			return noop, err
		}
		orig, err := os.ReadFile(abs)
		if err != nil {
			undo()
			return noop, err
		}
		ct, _, err := sealWithPath(abs, *st.Key, pr[1])
		if err != nil {
			undo()
			return noop, err
		}
		key, err := v.remote.noteKey("", id)
		if err != nil {
			undo()
			return noop, err
		}
		if err := v.remote.put(key, ct); err != nil {
			undo()
			return noop, err
		}
		done = append(done, prev{key, orig})
	}
	return undo, nil
}
