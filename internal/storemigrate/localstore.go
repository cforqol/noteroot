package storemigrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// LocalBook is one notebook's directories on this server's disks: the vault,
// the trash directory and the attachment directory (<ab>/<sha> inside).
type LocalBook struct {
	Slug, Vault, Trash, Resources string
	// Encrypted: the notebook is encrypted, so sealed ids may be written into
	// its vault (the move back to disk refuses them for a plain notebook).
	Encrypted bool
}

// LocalStore presents the notebooks on disk as an object store in the ADR 0007
// key scheme, so a migration can copy them like any other store (#358):
//
//	<id>/<nb>/vault/<Keyspace.VaultPath(rel)>   a note of a plain notebook
//	<id>/<nb>/vault/<ab>/<id>                   a note of an opaque notebook
//	<id>/<nb>/trash/<name> and <name>.json      a trashed note and its record
//	<sha>                                       an attachment (Sink: <id>/<nb>/blobs/<sha>)
//	.noteroot-store                             the marker, made up, never listed
//
// The attachment keys of a source are bare shas because that is the key the
// live reader uses, so the legacy and scoped units of a migration run as they
// are. Which files are notes is decided by the vault package (Ignored, IsNote,
// IsOpaqueObject, IsTrashName), never here, and opaque notes are copied as the
// sealed bytes they are: nothing is decrypted and no key is needed. Only
// regular files count: symlinks, dot names, temp files and .git are skipped.
//
// A listing is a sorted snapshot, rebuilt whenever List starts over (empty
// token); the token is the last key. Head and Get answer from the snapshot
// and read the file as it is now, rebuilding once for a key they do not know.
type LocalStore struct {
	ID    string
	Books []LocalBook
	// Sink marks the destination side of a move to disk (#359): Put writes
	// into the notebooks' directories (localsink.go), the attachment keys are
	// scoped, and Head and Get resolve a key to its file directly instead of
	// through the listing. Delete is unsupported in both modes: nothing is
	// ever removed through a store.
	Sink bool

	mu    sync.Mutex
	built bool
	snap  []localEntry

	// afterTemp runs between the fsync of a sink's temp file and its rename:
	// a test's "kill".
	afterTemp func()
}

type localEntry struct {
	key, abs string
}

// Only is a copy of the store that sees just the notebooks with these slugs
// (and their attachments): a migration of some notebooks.
func (s *LocalStore) Only(slugs []string) *LocalStore {
	keep := make(map[string]bool, len(slugs))
	for _, sl := range slugs {
		keep[sl] = true
	}
	c := &LocalStore{ID: s.ID, Sink: s.Sink}
	for _, b := range s.Books {
		if keep[b.Slug] {
			c.Books = append(c.Books, b)
		}
	}
	return c
}

func (s *LocalStore) valid() error {
	if !storeIDRe.MatchString(s.ID) {
		return errors.New("storemigrate: invalid store id")
	}
	return nil
}

// localRoot resolves a configured directory (it may be a symlink, say to
// another volume); ok is false when it does not exist.
func localRoot(dir string) (string, bool, error) {
	if dir == "" {
		return "", false, nil
	}
	root, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, unreadable()
	}
	return root, true, nil
}

// unreadable carries no path: only a reason code leaves this package.
func unreadable() error {
	return fmt.Errorf("%w: a notebook directory could not be read", objstore.ErrUnavailable)
}

func (s *LocalStore) build(ctx context.Context) ([]localEntry, error) {
	var out []localEntry
	for _, b := range s.Books {
		ks, err := objstore.NewKeyspace(s.ID, b.Slug)
		if err != nil {
			continue
		}
		for _, walk := range []func(context.Context, LocalBook, objstore.Keyspace, *[]localEntry) error{
			s.walkVault, s.walkTrash, s.walkBlobs,
		} {
			if err := walk(ctx, b, ks, &out); err != nil {
				return nil, err
			}
		}
	}
	// the same sha in two notebooks is one object: the first notebook's file
	sort.SliceStable(out, func(i, j int) bool { return out[i].key < out[j].key })
	uniq := out[:0]
	for _, e := range out {
		if n := len(uniq); n > 0 && uniq[n-1].key == e.key {
			continue
		}
		uniq = append(uniq, e)
	}
	return uniq, nil
}

func (s *LocalStore) walkVault(ctx context.Context, b LocalBook, ks objstore.Keyspace, out *[]localEntry) error {
	root, ok, err := localRoot(b.Vault)
	if err != nil || !ok {
		return err
	}
	return filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		if err != nil {
			return unreadable()
		}
		relOS, rerr := filepath.Rel(root, abs)
		if rerr != nil || relOS == "." {
			return nil
		}
		rel := filepath.ToSlash(relOS)
		if vault.Ignored(rel) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		var key string
		switch {
		case vault.IsOpaqueObject(rel):
			key = ks.Vault(rel[:2], rel[3:])
		case vault.IsNote(rel):
			if key, err = ks.VaultPath(rel); err != nil {
				return nil // a name no backend could hold
			}
		default:
			return nil
		}
		*out = append(*out, localEntry{key: key, abs: abs})
		return nil
	})
}

func (s *LocalStore) walkTrash(ctx context.Context, b LocalBook, ks objstore.Keyspace, out *[]localEntry) error {
	root, ok, err := localRoot(b.Trash)
	if err != nil || !ok {
		return err
	}
	ents, err := os.ReadDir(root)
	if err != nil {
		return unreadable()
	}
	for _, e := range ents {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		name := e.Name()
		if !e.Type().IsRegular() || strings.HasPrefix(name, ".") {
			continue
		}
		var key string
		if base, rec := strings.CutSuffix(name, ".json"); rec && vault.IsTrashName(base) {
			key, err = ks.TrashRecord(base)
		} else if !rec && vault.IsTrashName(name) {
			key, err = ks.TrashObject(name)
		} else {
			continue
		}
		if err == nil {
			*out = append(*out, localEntry{key: key, abs: filepath.Join(root, name)})
		}
	}
	return nil
}

func (s *LocalStore) walkBlobs(ctx context.Context, b LocalBook, ks objstore.Keyspace, out *[]localEntry) error {
	root, ok, err := localRoot(b.Resources)
	if err != nil || !ok {
		return err
	}
	dirs, err := os.ReadDir(root)
	if err != nil {
		return unreadable()
	}
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		files, err := os.ReadDir(filepath.Join(root, d.Name()))
		if err != nil {
			return unreadable()
		}
		for _, f := range files {
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			sha := f.Name()
			if !f.Type().IsRegular() || !shaRE.MatchString(sha) || sha[:2] != d.Name() {
				continue
			}
			key := sha
			if s.Sink {
				key = ks.Blob(sha)
			}
			*out = append(*out, localEntry{key: key, abs: filepath.Join(root, d.Name(), sha)})
		}
	}
	return nil
}

// BlobConflicts names the notebooks that hold an attachment whose sha another
// notebook holds in a different size (the sealed bytes of two keys for equal
// plaintext). The listing keeps one object per sha, so such notebooks cannot
// be copied faithfully and a migration must refuse them.
func (s *LocalStore) BlobConflicts(ctx context.Context) ([]string, error) {
	if err := s.valid(); err != nil {
		return nil, err
	}
	type seen struct {
		size int64
		slug string
	}
	first := map[string]seen{}
	bad := map[string]bool{}
	for _, b := range s.Books {
		ks, err := objstore.NewKeyspace(s.ID, b.Slug)
		if err != nil {
			continue
		}
		var ents []localEntry
		if err := s.walkBlobs(ctx, b, ks, &ents); err != nil {
			return nil, err
		}
		for _, e := range ents {
			info, err := localInfo(e)
			if err != nil {
				continue
			}
			sha := filepath.Base(e.abs)
			f, ok := first[sha]
			switch {
			case !ok:
				first[sha] = seen{info.Size, b.Slug}
			case f.size != info.Size:
				bad[f.slug], bad[b.Slug] = true, true
			}
		}
	}
	out := make([]string, 0, len(bad))
	for slug := range bad {
		out = append(out, slug)
	}
	sort.Strings(out)
	return out, nil
}

// snapshot returns the sorted listing, building it first when fresh is set or
// none exists yet.
func (s *LocalStore) snapshot(ctx context.Context, fresh bool) ([]localEntry, error) {
	if err := s.valid(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh || !s.built {
		snap, err := s.build(ctx)
		if err != nil {
			return nil, err
		}
		s.snap, s.built = snap, true
	}
	return s.snap, nil
}

func (s *LocalStore) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if err := objstore.ValidPrefix(prefix); err != nil {
		return objstore.Page{}, err
	}
	snap, err := s.snapshot(ctx, token == "")
	if err != nil {
		return objstore.Page{}, err
	}
	if limit <= 0 {
		limit = pageSize
	}
	i := sort.Search(len(snap), func(i int) bool { return snap[i].key > token && snap[i].key >= prefix })
	var p objstore.Page
	for ; i < len(snap) && strings.HasPrefix(snap[i].key, prefix); i++ {
		if len(p.Items) == limit {
			p.Next = p.Items[limit-1].Key
			break
		}
		if info, err := localInfo(snap[i]); err == nil {
			p.Items = append(p.Items, info)
		} // else: vanished since the snapshot
	}
	return p, nil
}

// localInfo describes the file as it is now; anything but a regular file is
// not found (a symlink put in its place is never followed).
func localInfo(e localEntry) (objstore.Info, error) {
	fi, err := os.Lstat(e.abs)
	if err != nil || !fi.Mode().IsRegular() {
		return objstore.Info{}, objstore.ErrNotFound
	}
	return objstore.Info{Key: e.key, Size: fi.Size(), ModTime: fi.ModTime()}, nil
}

func (s *LocalStore) marker() []byte {
	b, _ := json.Marshal(objstore.Marker{StoreID: s.ID, FormatVersion: objstore.MarkerFormat})
	return b
}

func (s *LocalStore) find(ctx context.Context, key string) (localEntry, error) {
	if s.Sink {
		return s.sinkEntry(key)
	}
	if err := objstore.ValidKey(key); err != nil {
		return localEntry{}, err
	}
	for fresh := false; ; fresh = true {
		snap, err := s.snapshot(ctx, fresh)
		if err != nil {
			return localEntry{}, err
		}
		i := sort.Search(len(snap), func(i int) bool { return snap[i].key >= key })
		if i < len(snap) && snap[i].key == key {
			return snap[i], nil
		}
		if fresh {
			return localEntry{}, objstore.ErrNotFound
		}
	}
}

func (s *LocalStore) Head(ctx context.Context, key string) (objstore.Info, error) {
	if key == objstore.MarkerKey {
		if err := s.valid(); err != nil {
			return objstore.Info{}, err
		}
		return objstore.Info{Key: key, Size: int64(len(s.marker()))}, nil
	}
	e, err := s.find(ctx, key)
	if err != nil {
		return objstore.Info{}, err
	}
	return localInfo(e)
}

func (s *LocalStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == objstore.MarkerKey {
		if err := s.valid(); err != nil {
			return nil, err
		}
		return io.NopCloser(bytes.NewReader(s.marker())), nil
	}
	e, err := s.find(ctx, key)
	if err != nil {
		return nil, err
	}
	before, err := os.Lstat(e.abs)
	if err != nil || !before.Mode().IsRegular() {
		return nil, objstore.ErrNotFound
	}
	// swapped for something else (a FIFO, say) between the check and the
	// open: openRegular refuses it without blocking
	f, err := openRegular(e.abs, before)
	if errors.Is(err, fs.ErrPermission) {
		return nil, objstore.ErrAccessDenied
	}
	if err != nil {
		return nil, objstore.ErrNotFound
	}
	return f, nil
}

func (s *LocalStore) Delete(context.Context, string) error { return objstore.ErrUnsupported }

// filtered is a store whose listing drops the keys keep refuses. A page that
// loses all its keys is empty but not the end: the token is the store's own.
type filtered struct {
	objstore.Store
	keep func(key string) bool
}

func (f filtered) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	p, err := f.Store.List(ctx, prefix, token, limit)
	if err != nil {
		return objstore.Page{}, err
	}
	kept := make([]objstore.Info, 0, len(p.Items))
	for _, it := range p.Items {
		if it.Key == objstore.MarkerKey || f.keep(it.Key) {
			kept = append(kept, it)
		}
	}
	return objstore.Page{Items: kept, Next: p.Next}, nil
}

// inBook splits a key of store id into the notebook slug and what follows it.
func inBook(id, key string) (slug, rest string, ok bool) {
	tail, ok := strings.CutPrefix(key, id+"/")
	if !ok {
		return "", "", false
	}
	return strings.Cut(tail, "/")
}

// Only scopes a view of an object store to the notebooks with these slugs: the
// listing keeps the marker and the objects under <id>/<slug>/, and drops bare
// keys, root objects and other stores. Reads pass through. (LocalStore.Only
// does the same for disks, where the attachments of a notebook are bare keys.)
func Only(st objstore.Store, id string, slugs []string) objstore.Store {
	keep := make(map[string]bool, len(slugs))
	for _, sl := range slugs {
		keep[sl] = true
	}
	return filtered{Store: st, keep: func(key string) bool {
		slug, _, ok := inBook(id, key)
		return ok && keep[slug]
	}}
}

// NotesOnly narrows a view of an object store to what moves back to disk: the
// notes (vault/) and the trash (trash/) of every notebook, and the marker. Git
// bundles, backups, platform snapshots, key fingerprints and meta/ stay where
// they are; they are rebuilt or belong to the store.
func NotesOnly(st objstore.Store, id string) objstore.Store {
	return filtered{Store: st, keep: func(key string) bool {
		_, rest, ok := inBook(id, key)
		return ok && (strings.HasPrefix(rest, "vault/") || strings.HasPrefix(rest, "trash/"))
	}}
}
