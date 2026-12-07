package objstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const fsTmpPrefix = ".objstore-tmp-"

// FS is a Store on the local filesystem: each key is a file under root.
// Writes are tmp file, fsync, rename, so readers never see a partial object.
type FS struct{ root string }

// NewFS creates root if missing and returns the store.
func NewFS(root string) (*FS, error) {
	if root == "" {
		return nil, errors.New("objstore: empty root")
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return nil, fmt.Errorf("objstore: mkdir root: %w", err)
	}
	return &FS{root: root}, nil
}

func (f *FS) path(key string) string { return filepath.Join(f.root, filepath.FromSlash(key)) }

func fsErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrNotExist):
		return ErrNotFound
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("%w: %v", ErrAccessDenied, err)
	}
	return err
}

func (f *FS) Put(ctx context.Context, key string, r io.Reader, size int64) (err error) {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	b, err := readExact(r, size)
	if err != nil {
		return err
	}
	p := f.path(key)
	dir := filepath.Dir(p)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fsErr(err)
	}
	tmp, err := os.CreateTemp(dir, fsTmpPrefix+"*")
	if err != nil {
		return fsErr(err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(tmp.Name())
		}
	}()
	if _, err = tmp.Write(b); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

func (f *FS) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := ValidKey(key); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fh, err := os.Open(f.path(key))
	if err != nil {
		return nil, fsErr(err)
	}
	if st, serr := fh.Stat(); serr == nil && st.IsDir() {
		_ = fh.Close()
		return nil, ErrNotFound
	}
	return fh, nil
}

func (f *FS) Head(ctx context.Context, key string) (Info, error) {
	if err := ValidKey(key); err != nil {
		return Info{}, err
	}
	if err := ctx.Err(); err != nil {
		return Info{}, err
	}
	st, err := os.Stat(f.path(key))
	if err != nil {
		return Info{}, fsErr(err)
	}
	if st.IsDir() {
		return Info{}, ErrNotFound
	}
	return Info{Key: key, Size: st.Size(), ModTime: st.ModTime()}, nil
}

func (f *FS) Delete(ctx context.Context, key string) error {
	if err := ValidKey(key); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(f.path(key)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fsErr(err)
	}
	return nil
}

func (f *FS) List(ctx context.Context, prefix, token string, limit int) (Page, error) {
	if err := ValidPrefix(prefix); err != nil {
		return Page{}, err
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	var infos []Info
	err := filepath.WalkDir(f.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || strings.HasPrefix(d.Name(), fsTmpPrefix) {
			return nil
		}
		rel, rerr := filepath.Rel(f.root, p)
		if rerr != nil {
			return rerr
		}
		key := filepath.ToSlash(rel)
		if !strings.HasPrefix(key, prefix) || key <= token {
			return nil
		}
		st, serr := d.Info()
		if serr != nil {
			return serr
		}
		infos = append(infos, Info{Key: key, Size: st.Size(), ModTime: st.ModTime()})
		return nil
	})
	if err != nil {
		return Page{}, fsErr(err)
	}
	sort.Slice(infos, func(i, j int) bool { return infos[i].Key < infos[j].Key })
	return paginate(infos, limit), nil
}
