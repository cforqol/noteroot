package storemigrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// The destination side of the move back to disk (#359). A LocalStore with Sink
// set takes the keys of its own listing (<id>/<nb>/vault|trash|blobs/...) and
// writes each straight into the notebook's real directory: the vault, the
// trash directory or the attachment directory. There is no staging copy, so
// the move needs no second set of the bytes.
//
// A write is a temp file in the target directory (hidden, so no listing shows
// it), fsync, then a rename onto the name, then an fsync of the directory: a
// reader sees the old file or the whole new one, and a kill leaves at most the
// hidden temp, which the next write of the same name replaces. A file already
// there with the very same bytes is left untouched. A key is accepted only
// when it is the canonical key of a file the notebook itself would hold (the
// vault package decides what a note is); anything else, a path that climbs out
// of the directory, a symlink on the way or in the place of the file, is
// refused with ErrBadKey and nothing is created.
//
// Every create, rename and remove of a write goes through an os.Root opened on
// the notebook directory: a directory swapped for a symlink between the check
// and the write cannot lead the write out of the notebook directory (the
// stdlib refuses the escape). What a swap can still do is redirect a write to
// another folder inside the same notebook directory; that is a known residual
// (docs/threat-model.md).

// ErrSinkRefused names the refusal of a path: a symlink, a directory in the
// place of a file or the other way round. It is an ErrBadKey.
var ErrSinkRefused = fmt.Errorf("%w: the path is not a plain file in a plain directory", objstore.ErrBadKey)

const (
	sinkTempSuffix = ".nrtmp"
	// staleNames marks a vault root that received new sealed notes: an empty
	// file that survives a kill, so the run that finishes after a resume still
	// rebuilds the name index.
	staleNames = ".nr-tolocal"
)

// localWrite is the typed error of a failed local write. It carries no path
// and no OS text; a full disk (or an exceeded quota) is told apart.
func localWrite(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return ErrNoSpace
	}
	return ErrLocalWrite
}

type sinkTarget struct {
	dir string // the notebook's directory, as configured
	rel string // slash path of the file inside it
	// opaque: a sealed note, which makes the vault an opaque one
	opaque bool
}

func refusedKey() error {
	return fmt.Errorf("%w: not a key of a file this notebook holds", objstore.ErrBadKey)
}

// target maps a key of the sink to the file it stands for. It is the inverse
// of what the listing does, and it is strict: a key whose canonical form is a
// different string is refused, so one file never has two keys.
func (s *LocalStore) target(key string) (sinkTarget, error) {
	if err := s.valid(); err != nil {
		return sinkTarget{}, err
	}
	if err := objstore.ValidKey(key); err != nil {
		return sinkTarget{}, err
	}
	slug, rest, ok := inBook(s.ID, key)
	if !ok {
		return sinkTarget{}, refusedKey()
	}
	var b LocalBook
	found := false
	for _, c := range s.Books {
		if c.Slug == slug {
			b, found = c, true
			break
		}
	}
	ks, err := objstore.NewKeyspace(s.ID, slug)
	if !found || err != nil {
		return sinkTarget{}, refusedKey()
	}
	kind, name, _ := strings.Cut(rest, "/")
	switch kind {
	case "vault":
		rel, ok := vault.LocalRel(name)
		if !ok {
			return sinkTarget{}, refusedKey()
		}
		if vault.IsOpaqueObject(rel) {
			if !b.Encrypted {
				// a sealed id in a plain notebook would flip it to the opaque layout
				return sinkTarget{}, refusedKey()
			}
			return sinkTarget{dir: b.Vault, rel: rel, opaque: true}, nil
		}
		if canon, err := ks.VaultPath(rel); err != nil || canon != key || !vault.IsNote(rel) {
			return sinkTarget{}, refusedKey()
		}
		return sinkTarget{dir: b.Vault, rel: rel}, nil
	case "trash":
		seg, err := url.PathUnescape(name)
		if err != nil || seg == "" || strings.ContainsAny(seg, "/\\\x00") || strings.HasPrefix(seg, ".") {
			return sinkTarget{}, refusedKey()
		}
		base, rec := strings.CutSuffix(seg, ".json")
		var canon string
		if rec && vault.IsTrashName(base) {
			canon, err = ks.TrashRecord(base)
		} else if !rec && vault.IsTrashName(seg) {
			canon, err = ks.TrashObject(seg)
		} else {
			return sinkTarget{}, refusedKey()
		}
		if err != nil || canon != key {
			return sinkTarget{}, refusedKey()
		}
		return sinkTarget{dir: b.Trash, rel: seg}, nil
	case "blobs":
		if !shaRE.MatchString(name) {
			return sinkTarget{}, refusedKey()
		}
		return sinkTarget{dir: b.Resources, rel: name[:2] + "/" + name}, nil
	}
	return sinkTarget{}, refusedKey()
}

// DirOf is the notebook directory an object of the sink would be written
// into: what a free-space check measures.
func (s *LocalStore) DirOf(key string) (string, error) {
	t, err := s.target(key)
	return t.dir, err
}

// walkDirs follows the directories of rel below root one by one and refuses a
// link or a non-directory. With create it makes the missing ones (through an
// os.Root, so a swapped parent cannot lead out of root); without, a missing
// one is ErrNotFound. It returns the directory the file lives in.
func walkDirs(root, rel string, create bool) (string, error) {
	cur := root
	var rt *os.Root
	if create {
		var err error
		if rt, err = os.OpenRoot(root); err != nil {
			return "", localWrite(err)
		}
		defer func() { _ = rt.Close() }()
	}
	dirs, _ := filepath.Split(filepath.FromSlash(rel))
	made := ""
	for _, seg := range strings.Split(filepath.ToSlash(strings.TrimSuffix(dirs, string(filepath.Separator))), "/") {
		if seg == "" {
			continue
		}
		next := filepath.Join(cur, seg)
		made = path.Join(made, seg)
		fi, err := os.Lstat(next)
		if errors.Is(err, fs.ErrNotExist) {
			if !create {
				return "", objstore.ErrNotFound
			}
			if err = rt.Mkdir(filepath.FromSlash(made), 0o755); err == nil || errors.Is(err, fs.ErrExist) {
				fi, err = os.Lstat(next)
			}
			if err != nil {
				return "", localWrite(err)
			}
		}
		if err != nil {
			return "", unreadable()
		}
		if !fi.IsDir() {
			return "", ErrSinkRefused // a link, or a file where a folder must go
		}
		cur = next
	}
	return cur, nil
}

// sinkEntry resolves a key to its file as it is now, without creating
// anything: the answer of Head and Get on a sink. A link on the way is a miss.
func (s *LocalStore) sinkEntry(key string) (localEntry, error) {
	t, err := s.target(key)
	if err != nil {
		return localEntry{}, err
	}
	root, ok, err := localRoot(t.dir)
	if err != nil {
		return localEntry{}, err
	}
	if !ok {
		return localEntry{}, objstore.ErrNotFound
	}
	dir, err := walkDirs(root, t.rel, false)
	if err != nil {
		if errors.Is(err, ErrSinkRefused) {
			err = objstore.ErrNotFound
		}
		return localEntry{}, err
	}
	return localEntry{key: key, abs: filepath.Join(dir, filepath.Base(filepath.FromSlash(t.rel)))}, nil
}

// sameBytes reports whether both are regular files with the same content.
func sameBytes(a, b string, fa, fb os.FileInfo) bool {
	if fa.Size() != fb.Size() {
		return false
	}
	ha, ok := hashFile(a, fa)
	if !ok {
		return false
	}
	hb, ok := hashFile(b, fb)
	return ok && ha == hb
}

// tagWriter marks the errors of the disk side of a copy, so a failing source
// body is not taken for a failing disk.
type tagWriter struct{ f *os.File }

func (w tagWriter) Write(p []byte) (int, error) {
	n, err := w.f.Write(p)
	if err != nil {
		err = localWrite(err)
	}
	return n, err
}

// Put writes the object atomically into its notebook directory. Only a sink
// writes; a source answers ErrUnsupported. A failure of the disk is an
// ErrLocalWrite (ErrNoSpace when it is full), never an ErrUnavailable: the
// store is not what failed.
func (s *LocalStore) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if !s.Sink {
		return objstore.ErrUnsupported
	}
	t, err := s.target(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.MkdirAll(t.dir, 0o755); err != nil {
		return localWrite(err)
	}
	root, _, err := localRoot(t.dir)
	if err != nil {
		return localWrite(err)
	}
	if t.opaque {
		if err := vault.MarkOpaque(root); err != nil {
			return localWrite(err)
		}
	}
	dir, err := walkDirs(root, t.rel, true)
	if err != nil {
		return err
	}
	rt, err := os.OpenRoot(root)
	if err != nil {
		return localWrite(err)
	}
	defer func() { _ = rt.Close() }()
	relDir := filepath.Dir(filepath.FromSlash(t.rel))
	base := filepath.Base(filepath.FromSlash(t.rel))
	final, temp := filepath.Join(relDir, base), filepath.Join(relDir, "."+base+sinkTempSuffix)
	mode := os.FileMode(0o644)
	cur, err := rt.Lstat(final)
	switch {
	case err == nil && !cur.Mode().IsRegular():
		return ErrSinkRefused
	case err == nil:
		mode = cur.Mode().Perm()
	case !errors.Is(err, fs.ErrNotExist):
		return localWrite(err)
	}
	if t.opaque && cur == nil {
		// a new sealed id: the name index is rebuilt once the run is done
		f, err := rt.OpenFile(staleNames, os.O_WRONLY|os.O_CREATE, 0o600)
		if err != nil {
			return localWrite(err)
		}
		if err := f.Close(); err != nil {
			return localWrite(err)
		}
	}
	// a leftover of a killed write (or a link planted in its place) goes first
	if err := rt.Remove(temp); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return localWrite(err)
	}
	f, err := rt.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return localWrite(err)
	}
	// no defer: a killed process leaves the temp, and so does a test that
	// panics here; every other way out removes it
	fail := func(err error) error {
		_ = f.Close()
		_ = rt.Remove(temp)
		return err
	}
	n, err := io.Copy(tagWriter{f}, io.LimitReader(r, size+1))
	switch {
	case err != nil:
		return fail(err)
	case n != size:
		return fail(fmt.Errorf("storemigrate: body is %d bytes, declared %d", n, size))
	}
	if err := f.Chmod(mode); err != nil {
		return fail(localWrite(err))
	}
	if err := f.Sync(); err != nil {
		return fail(localWrite(err))
	}
	if err := f.Close(); err != nil {
		_ = rt.Remove(temp)
		return localWrite(err)
	}
	if s.afterTemp != nil {
		s.afterTemp()
	}
	if cur != nil {
		if nf, err := rt.Lstat(temp); err == nil && sameBytes(filepath.Join(dir, base), filepath.Join(dir, "."+base+sinkTempSuffix), cur, nf) {
			_ = rt.Remove(temp)
			return nil
		}
	}
	if err := rt.Rename(temp, final); err != nil {
		_ = rt.Remove(temp)
		return localWrite(err)
	}
	if d, err := rt.Open(relDir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// SweepTemps removes the hidden temp files a killed or cancelled write left in
// the notebooks' directories (".<name>.nrtmp", regular files or links, never
// followed). It is best effort: the next sweep tries again.
func (s *LocalStore) SweepTemps() {
	if !s.Sink {
		return
	}
	for _, b := range s.Books {
		for _, dir := range []string{b.Vault, b.Trash, b.Resources} {
			root, ok, err := localRoot(dir)
			if err != nil || !ok {
				continue
			}
			_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
				if err != nil {
					return nil // a folder that cannot be read is left alone
				}
				if n := d.Name(); !d.IsDir() && strings.HasPrefix(n, ".") && strings.HasSuffix(n, sinkTempSuffix) {
					_ = os.Remove(p)
				}
				return nil
			})
		}
	}
}

// RebuildNames empties the name index of every notebook that got new sealed
// notes in this move, so that the next unlock rebuilds it from the sealed
// headers (as a hydration into an empty cache does). A manifest that is not a
// plain file is left alone. The mark of a notebook goes last, so a failure is
// repeated by the next run.
func (s *LocalStore) RebuildNames() error {
	if !s.Sink {
		return nil
	}
	for _, b := range s.Books {
		root, ok, err := localRoot(b.Vault)
		if err != nil {
			return localWrite(err)
		}
		if !ok {
			continue
		}
		rt, err := os.OpenRoot(root)
		if err != nil {
			return localWrite(err)
		}
		err = resetNames(rt)
		_ = rt.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func resetNames(rt *os.Root) error {
	if fi, err := rt.Lstat(staleNames); err != nil || !fi.Mode().IsRegular() {
		return nil // this notebook got no new sealed note
	}
	if fi, err := rt.Lstat(vault.ManifestFile); err == nil && fi.Mode().IsRegular() && fi.Size() > 0 {
		f, err := rt.OpenFile(vault.ManifestFile, os.O_WRONLY|os.O_TRUNC, 0)
		if err != nil {
			return localWrite(err)
		}
		if err := f.Close(); err != nil {
			return localWrite(err)
		}
	}
	if err := rt.Remove(staleNames); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return localWrite(err)
	}
	return nil
}
