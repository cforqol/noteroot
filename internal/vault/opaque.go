package vault

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noteroot/internal/crypt"
)

// Opaque layout wiring (ADR 0006, #214). A vault whose root holds a sealed
// manifest (ManifestFile) is in the opaque layout: notes live under random
// ids and the NameIndex maps paths to them. A note that a conversion has
// not reached yet is still a plain file at its path; reads and listings
// fall back to it, so an interrupted conversion never hides a note.

// indexCache holds one NameIndex per vault root. The index carries a copy
// of the key, so the keyring's release hook drops it on lock and disable.
var indexCache = struct {
	mu sync.Mutex
	m  map[string]*NameIndex
}{m: map[string]*NameIndex{}}

func init() { crypt.Keys.OnRelease(dropNames) }

func dropNames(root string) {
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	delete(indexCache.m, filepath.Clean(root))
}

// forgetNamesForTest drops the cached index so the next use reloads the
// manifest from disk.
func forgetNamesForTest(root string) { dropNames(root) }

func namesCached(root string) bool {
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	_, ok := indexCache.m[filepath.Clean(root)]
	return ok
}

// IsOpaque reports whether the vault at root is in the opaque layout.
func IsOpaque(root string) bool {
	_, err := os.Stat(filepath.Join(root, ManifestFile))
	return err == nil
}

// InitOpaque switches an encrypted, unlocked vault to the opaque layout by
// writing an empty manifest. It is a no-op when the layout is already on.
// Existing plain notes stay readable until a conversion moves them.
func InitOpaque(root string) error {
	st := crypt.Keys.Lookup(root)
	if !st.Enabled || st.Key == nil {
		return crypt.ErrLocked
	}
	defer st.Key.Zero()
	if IsOpaque(root) {
		return nil
	}
	idx, err := OpenNames(root, *st.Key)
	if err != nil {
		return err
	}
	if err := idx.Save(); err != nil {
		return err
	}
	cacheIndex(root, idx)
	return nil
}

func cacheIndex(root string, idx *NameIndex) {
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	indexCache.m[filepath.Clean(root)] = idx
}

// index returns the vault's name index, or nil for the plain layout. A
// locked vault in the opaque layout answers crypt.ErrLocked: without the
// key there is no listing, not even of names.
func (v *Vault) index() (*NameIndex, error) {
	st := v.state()
	if !st.Enabled || !IsOpaque(v.root) {
		return nil, nil
	}
	if st.Key == nil {
		return nil, crypt.ErrLocked
	}
	defer st.Key.Zero()
	indexCache.mu.Lock()
	defer indexCache.mu.Unlock()
	root := filepath.Clean(v.root)
	if idx, ok := indexCache.m[root]; ok {
		return idx, nil
	}
	idx, err := OpenNames(v.root, *st.Key)
	if err != nil {
		return nil, err
	}
	indexCache.m[root] = idx
	return idx, nil
}

// locate returns the absolute file of a cleaned note path: the opaque file
// when the index knows the note, else the plain file at the path itself.
func (v *Vault) locate(clean string, idx *NameIndex) (string, error) {
	if idx != nil {
		if id, ok := idx.Lookup(clean); ok {
			return v.resolve(FileFor(id))
		}
	}
	return v.resolve(clean)
}

// legacyExists reports whether a plain file or folder sits at clean.
func (v *Vault) legacyExists(clean string) bool {
	abs, err := v.resolve(clean)
	if err != nil {
		return false
	}
	_, err = os.Lstat(abs)
	return err == nil
}

// refreshHeaders rewrites the sealed header path of the given notes after a
// rename, so the files stay the source of truth and a rebuild never brings
// an old path back. The manifest is already saved, so a failure here is
// logged (without the name) and not fatal.
func (v *Vault) refreshHeaders(idx *NameIndex, paths []string) {
	st := v.state()
	if st.Key == nil {
		return
	}
	defer st.Key.Zero()
	for _, p := range paths {
		id, ok := idx.Lookup(p)
		if !ok {
			continue
		}
		if err := resealWithPath(filepath.Join(v.root, FileFor(id)), *st.Key, p); err != nil {
			report(slog.LevelWarn, "vault: sealed header path not refreshed after rename", "id", id, "err", err)
		}
	}
}

// resealWithPath rewrites one encrypted file with a new sealed path,
// keeping content, sealed mtime and mode.
func resealWithPath(abs string, k crypt.Key, newPath string) error {
	f, err := os.Open(abs)
	if err != nil {
		return err
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r, err := crypt.NewReader(f, k)
	if err != nil {
		_ = f.Close()
		return err
	}
	body, err := io.ReadAll(r)
	_ = f.Close()
	if err != nil {
		return err
	}
	ct, err := crypt.SealMeta(k, body, crypt.Meta{Path: newPath, MTime: r.Meta().MTime})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(abs), "."+filepath.Base(abs)+".hdr.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(ct); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(fi.Mode().Perm()); err != nil {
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
	if err := os.Chtimes(name, crypt.NormalizedTime, crypt.NormalizedTime); err != nil {
		return err
	}
	return os.Rename(name, abs)
}

// renameOpaque is Rename for a note the index knows.
func (v *Vault) renameOpaque(idx *NameIndex, src, dst string) error {
	if v.legacyExists(dst) {
		return ErrConflict
	}
	if err := idx.Rename(src, dst); err != nil {
		return err
	}
	if err := idx.Save(); err != nil {
		return err
	}
	v.refreshHeaders(idx, []string{dst})
	return nil
}

// AllFiles lists every file a conversion or an estimate has to look at: the
// indexed notes of the opaque layout and the plain files not yet converted.
func (v *Vault) AllFiles() ([]string, error) {
	files, err := v.ConvertFiles()
	if err != nil {
		return nil, err
	}
	idx, err := v.index()
	if err != nil || idx == nil {
		return files, err
	}
	for _, e := range idx.List() {
		files = append(files, e.Path)
	}
	return files, nil
}

// notesUnder lists the indexed notes at or below a folder.
func notesUnder(idx *NameIndex, dir string) []string {
	var out []string
	for _, e := range idx.List() {
		if strings.HasPrefix(e.Path, dir+"/") {
			out = append(out, e.Path)
		}
	}
	return out
}

// renameDirOpaque is RenameDir for a folder the index knows.
func (v *Vault) renameDirOpaque(idx *NameIndex, src, dst string) error {
	if v.legacyExists(dst) {
		return ErrConflict
	}
	moved := notesUnder(idx, src)
	if err := idx.RenameDir(src, dst); err != nil {
		return err
	}
	if err := idx.Save(); err != nil {
		return err
	}
	for i, p := range moved {
		moved[i] = dst + p[len(src):]
	}
	v.refreshHeaders(idx, moved)
	return nil
}

// mkdirOpaque records a folder in the index.
func (v *Vault) mkdirOpaque(idx *NameIndex, clean string) error {
	if idx.IsDir(clean) || v.legacyExists(clean) {
		return ErrConflict
	}
	if err := idx.AddDir(clean); err != nil {
		return err
	}
	return idx.Save()
}

// removeDirOpaque removes a folder the index knows, and the plain folder
// skeleton a conversion left behind, when it holds no files.
func (v *Vault) removeDirOpaque(idx *NameIndex, clean string) error {
	if err := idx.RemoveDir(clean); err != nil {
		return err
	}
	if err := idx.Save(); err != nil {
		return err
	}
	if v.legacyExists(clean) {
		if err := v.removeDirPlain(clean); err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// treeEntries merges the index into a tree built from plain files.
func (v *Vault) mergeIndex(root *Node, idx *NameIndex) {
	byPath := map[string]*Node{"": root}
	var index func(n *Node)
	index = func(n *Node) {
		for _, c := range n.Children {
			byPath[c.Path] = c
			index(c)
		}
	}
	index(root)
	dir := func(p string) *Node {
		if n, ok := byPath[p]; ok {
			return n
		}
		parent := root
		prefix := ""
		for _, seg := range strings.Split(p, "/") {
			if prefix == "" {
				prefix = seg
			} else {
				prefix += "/" + seg
			}
			n, ok := byPath[prefix]
			if !ok {
				n = &Node{Name: seg, Path: prefix, IsDir: true}
				parent.Children = append(parent.Children, n)
				byPath[prefix] = n
			}
			parent = n
		}
		return parent
	}
	for _, d := range idx.Dirs() {
		dir(d)
	}
	for _, e := range idx.List() {
		if !IsNote(e.Path) {
			continue
		}
		parent := dir(parentKey(e.Path))
		var size int64
		var mtime time.Time
		if abs, err := v.resolve(FileFor(e.ID)); err == nil {
			if fi, err := os.Stat(abs); err == nil {
				size, mtime = v.plainStat(abs, fi)
			}
		}
		parent.Children = append(parent.Children, &Node{
			Name: filepath.Base(e.Path), Path: e.Path, Size: size, ModTime: mtime.Unix(),
		})
	}
}

// dropFanOut removes the two-character fan-out folders of the opaque files
// (ab/, 3f/, ...) from a tree walked on disk: their notes were skipped, so
// what is left is an empty folder that is not a folder of the notebook.
func dropFanOut(root *Node) {
	kept := root.Children[:0]
	for _, c := range root.Children {
		if c.IsDir && len(c.Name) == 2 && validID(c.Name+strings.Repeat("0", 30)) && len(c.Children) == 0 {
			continue
		}
		kept = append(kept, c)
	}
	root.Children = kept
}
