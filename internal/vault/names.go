package vault

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"noteroot/internal/crypt"
)

// The opaque layout (ADR 0006, #209). An encrypted notebook stores each
// note under a random id, in a two-character fan-out directory and without
// an extension, so the disk shows neither names nor tree. The note's real
// path, and its mtime, live in the sealed header of the file itself, which
// makes the files the source of truth. NameIndex is the encrypted manifest
// that maps paths to ids for fast listing: a cache that can always be
// rebuilt by reading the headers, so losing it costs a scan, never data.

// ManifestFile is the sealed manifest's name at the vault root. It starts
// with a dot, so the vault's own listing ignores it.
const ManifestFile = ".nr-manifest"

const manifestVersion = 1

// NewID returns a fresh 128-bit random note id (32 hex characters). An id
// is never derived from a name.
func NewID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("vault: no randomness: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// validID reports whether s has the shape of an id. It guards every place
// an id becomes a file name.
func validID(s string) bool {
	if len(s) != 32 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

// IsID reports whether s has the shape of an opaque note id.
func IsID(s string) bool { return validID(s) }

// FileFor is the vault-relative file of an id: ab/abcdef…, no extension.
func FileFor(id string) string { return id[:2] + "/" + id }

// NameEntry is one note of the index.
type NameEntry struct {
	ID   string
	Path string
}

type manifest struct {
	V     int               `json:"v"`
	Files map[string]string `json:"files"` // id -> path
	Dirs  []string          `json:"dirs"`  // folders that exist without notes
}

// NameIndex maps note paths to ids. It is safe for concurrent use.
type NameIndex struct {
	root string
	key  crypt.Key

	saveMu  sync.Mutex // snapshots reach the disk in the order they were taken
	mu      sync.RWMutex
	byPath  map[string]string
	byID    map[string]string
	dirs    map[string]bool // explicit (possibly empty) folders
	rebuilt bool
	orphans []string
}

// OpenNames loads the manifest under root, or rebuilds the index from the
// note headers when the manifest is missing or unreadable with key.
func OpenNames(root string, key crypt.Key) (*NameIndex, error) {
	n := &NameIndex{
		root: root, key: key,
		byPath: map[string]string{}, byID: map[string]string{}, dirs: map[string]bool{},
	}
	if n.load() {
		return n, nil
	}
	if err := n.rebuild(); err != nil {
		return nil, err
	}
	if len(n.byID) > 0 || len(n.orphans) > 0 {
		n.rebuilt = true
		if err := n.Save(); err != nil {
			return nil, err
		}
	}
	return n, nil
}

// load reads the manifest; false means it must be rebuilt.
func (n *NameIndex) load() bool {
	raw, err := os.ReadFile(filepath.Join(n.root, ManifestFile))
	if err != nil {
		return false
	}
	pt, err := crypt.Open(n.key, raw)
	if err != nil {
		return false
	}
	var m manifest
	if json.Unmarshal(pt, &m) != nil || m.V != manifestVersion {
		return false
	}
	for id, p := range m.Files {
		clean, err := Rel(p)
		if !validID(id) || err != nil || clean != p {
			return false
		}
		n.byID[id], n.byPath[p] = p, id
	}
	for _, d := range m.Dirs {
		n.dirs[d] = true
	}
	return true
}

// rebuild reads the sealed header of every id-shaped file under root. A
// file whose key or header does not fit (plain notes, version 1 files,
// someone else's files) is not part of this layout and is left alone.
func (n *NameIndex) rebuild() error {
	type found struct {
		id    string
		path  string
		mtime time.Time
	}
	best := map[string]found{}
	err := filepath.WalkDir(n.root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if abs != n.root && strings.HasPrefix(name, ".") {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() || !validID(name) || filepath.Base(filepath.Dir(abs)) != name[:2] {
			return nil
		}
		f, err := os.Open(abs)
		if err != nil {
			return nil
		}
		defer func() { _ = f.Close() }()
		fi, err := f.Stat()
		if err != nil {
			return nil
		}
		info, err := crypt.Inspect(f, fi.Size(), n.key)
		if err != nil || info.Meta.Path == "" {
			return nil
		}
		if clean, err := Rel(info.Meta.Path); err != nil || clean != info.Meta.Path {
			return nil
		}
		cur, dup := best[info.Meta.Path]
		switch {
		case !dup:
			best[info.Meta.Path] = found{name, info.Meta.Path, info.Meta.MTime}
		case info.Meta.MTime.After(cur.mtime):
			n.orphans = append(n.orphans, cur.id)
			best[info.Meta.Path] = found{name, info.Meta.Path, info.Meta.MTime}
		default:
			n.orphans = append(n.orphans, name)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("vault: rebuild name index: %w", err)
	}
	for p, f := range best {
		n.byPath[p], n.byID[f.id] = f.id, p
	}
	sort.Strings(n.orphans)
	return nil
}

// Rebuilt reports whether the index had to be rebuilt from the headers.
func (n *NameIndex) Rebuilt() bool { return n.rebuilt }

// Orphans lists ids that share a path with a newer file, left by an
// interrupted conversion. The caller may delete them.
func (n *NameIndex) Orphans() []string { return append([]string(nil), n.orphans...) }

// Lookup returns the id of path.
func (n *NameIndex) Lookup(p string) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	id, ok := n.byPath[p]
	return id, ok
}

// PathOf returns the path of id.
func (n *NameIndex) PathOf(id string) (string, bool) {
	n.mu.RLock()
	defer n.mu.RUnlock()
	p, ok := n.byID[id]
	return p, ok
}

// Ensure returns the id of path, minting one when the note is new.
func (n *NameIndex) Ensure(p string) (id string, created bool, err error) {
	clean, err := Rel(p)
	if err != nil {
		return "", false, err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if id, ok := n.byPath[clean]; ok {
		return id, false, nil
	}
	if n.dirSet()[clean] {
		return "", false, ErrConflict
	}
	for {
		id = NewID()
		if _, taken := n.byID[id]; !taken {
			break
		}
	}
	n.byPath[clean], n.byID[id] = id, clean
	return id, true, nil
}

// Adopt records an existing id for path, as a conversion does for the
// file it just wrote. An id already used by another path is refused.
func (n *NameIndex) Adopt(id, p string) error {
	clean, err := Rel(p)
	if err != nil || !validID(id) {
		return fmt.Errorf("vault: adopt: invalid id or path")
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if cur, ok := n.byID[id]; ok && cur != clean {
		return ErrConflict
	}
	if cur, ok := n.byPath[clean]; ok && cur != id {
		return ErrConflict
	}
	n.byPath[clean], n.byID[id] = id, clean
	return nil
}

// Remove forgets path and returns its id.
func (n *NameIndex) Remove(p string) (string, bool) {
	n.mu.Lock()
	defer n.mu.Unlock()
	id, ok := n.byPath[p]
	if !ok {
		return "", false
	}
	delete(n.byPath, p)
	delete(n.byID, id)
	return id, true
}

// Rename moves a note to a new path; its id never changes.
func (n *NameIndex) Rename(from, to string) error {
	clean, err := Rel(to)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	id, ok := n.byPath[from]
	if !ok {
		return ErrNotFound
	}
	if _, exists := n.byPath[clean]; exists || n.dirSet()[clean] {
		return ErrConflict
	}
	delete(n.byPath, from)
	n.byPath[clean], n.byID[id] = id, clean
	return nil
}

// dirSet is every folder that exists: explicit ones and the ancestors of
// notes and explicit folders. The caller holds the lock.
func (n *NameIndex) dirSet() map[string]bool {
	out := map[string]bool{}
	add := func(p string) {
		for d := path.Dir(p); d != "." && d != "/"; d = path.Dir(d) {
			out[d] = true
		}
	}
	for p := range n.byPath {
		add(p)
	}
	for d := range n.dirs {
		out[d] = true
		add(d)
	}
	return out
}

// Dirs lists every folder, sorted.
func (n *NameIndex) Dirs() []string {
	n.mu.RLock()
	defer n.mu.RUnlock()
	var out []string
	for d := range n.dirSet() {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// IsDir reports whether p is a folder.
func (n *NameIndex) IsDir(p string) bool {
	n.mu.RLock()
	defer n.mu.RUnlock()
	return n.dirSet()[p]
}

// AddDir records a folder, which may stay empty.
func (n *NameIndex) AddDir(p string) error {
	clean, err := Rel(p)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if _, isNote := n.byPath[clean]; isNote {
		return ErrConflict
	}
	n.dirs[clean] = true
	return nil
}

// RemoveDir drops an empty folder.
func (n *NameIndex) RemoveDir(p string) error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.dirSet()[p] {
		return ErrNotFound
	}
	for q := range n.byPath {
		if strings.HasPrefix(q, p+"/") {
			return ErrConflict
		}
	}
	for d := range n.dirs {
		if d == p || strings.HasPrefix(d, p+"/") {
			delete(n.dirs, d)
		}
	}
	return nil
}

// RenameDir moves a folder and everything under it.
func (n *NameIndex) RenameDir(from, to string) error {
	clean, err := Rel(to)
	if err != nil {
		return err
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	dirs := n.dirSet()
	if !dirs[from] {
		return ErrNotFound
	}
	if dirs[clean] || strings.HasPrefix(clean, from+"/") {
		return ErrConflict
	}
	if _, isNote := n.byPath[clean]; isNote {
		return ErrConflict
	}
	for p, id := range n.byPath {
		if strings.HasPrefix(p, from+"/") {
			np := clean + p[len(from):]
			delete(n.byPath, p)
			n.byPath[np], n.byID[id] = id, np
		}
	}
	for d := range n.dirs {
		if d == from || strings.HasPrefix(d, from+"/") {
			delete(n.dirs, d)
			n.dirs[clean+d[len(from):]] = true
		}
	}
	return nil
}

// List returns every note sorted by path.
func (n *NameIndex) List() []NameEntry {
	n.mu.RLock()
	defer n.mu.RUnlock()
	out := make([]NameEntry, 0, len(n.byPath))
	for p, id := range n.byPath {
		out = append(out, NameEntry{ID: id, Path: p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// Save writes the sealed manifest atomically: temp file, fsync, rename.
func (n *NameIndex) Save() error {
	n.saveMu.Lock()
	defer n.saveMu.Unlock()
	n.mu.RLock()
	m := manifest{V: manifestVersion, Files: make(map[string]string, len(n.byID))}
	for id, p := range n.byID {
		m.Files[id] = p
	}
	for d := range n.dirs {
		m.Dirs = append(m.Dirs, d)
	}
	n.mu.RUnlock()
	sort.Strings(m.Dirs)
	pt, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ct, err := crypt.SealMeta(n.key, pt, crypt.Meta{MTime: time.Now()})
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(n.root, ManifestFile+".tmp.*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(ct); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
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
	if err := os.Rename(name, filepath.Join(n.root, ManifestFile)); err != nil {
		return err
	}
	syncDir(n.root)
	return nil
}
