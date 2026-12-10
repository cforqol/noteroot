package notebooks

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/vault"
)

// DecryptTo writes a fully decrypted copy of a notebook's vault, trash and
// resources under outDir, leaving the source untouched. It needs no
// server, keyring or registry, which makes it the recovery path when the
// app is unavailable. Files that are not encrypted are copied as they
// are. outDir must be empty or absent and outside the notebook.
func DecryptTo(ctx context.Context, l Layout, k crypt.Key, outDir string) (int, error) {
	absOut, err := filepath.Abs(outDir)
	if err != nil {
		return 0, err
	}
	absRoot, err := filepath.Abs(l.Root())
	if err != nil {
		return 0, err
	}
	if absOut == absRoot || strings.HasPrefix(absOut, absRoot+string(filepath.Separator)) {
		return 0, errors.New("output directory must be outside the notebook")
	}
	if ents, err := os.ReadDir(absOut); err == nil && len(ents) > 0 {
		return 0, errors.New("output directory is not empty")
	} else if err != nil && !os.IsNotExist(err) {
		return 0, err
	}

	n := 0
	for _, part := range []struct{ src, dst string }{
		{l.Vault(), "vault"}, {l.Trash(), "trash"}, {l.Resources(), "resources"},
		{l.Backups(), "backups"}, {l.History(), "history"},
	} {
		err := filepath.WalkDir(part.src, func(p string, d os.DirEntry, werr error) error {
			if werr != nil {
				if os.IsNotExist(werr) && p == part.src {
					return filepath.SkipDir
				}
				return werr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			rel, rerr := filepath.Rel(part.src, p)
			if rerr != nil || rel == "." {
				return rerr
			}
			if d.IsDir() {
				if d.Name() == ".git" {
					return filepath.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
				return nil
			}
			// The opaque layout: the name is in the sealed header (vault) or
			// the sealed record (trash), never on disk, and the manifest is
			// not needed.
			if dst, mtime, ok := opaqueTarget(part.dst, p, d.Name(), absOut, k); ok {
				if err := decryptCopy(p, dst, k); err != nil {
					return &ConvertError{Path: filepath.ToSlash(filepath.Join(part.dst, rel)), Err: err}
				}
				if !mtime.IsZero() {
					_ = os.Chtimes(dst, mtime, mtime)
				}
				n++
				return nil
			}
			if part.dst == "trash" && !strings.HasSuffix(d.Name(), ".md") {
				return nil
			}
			dst := filepath.Join(absOut, part.dst, rel)
			if err := decryptCopy(p, dst, k); err != nil {
				return &ConvertError{Path: filepath.ToSlash(filepath.Join(part.dst, rel)), Err: err}
			}
			n++
			return nil
		})
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// opaqueTarget maps an opaque file to the plain path it is restored to
// under outDir. ok is false for anything that is not an opaque file the key
// can read, which is then handled like any other file. A path that is
// already taken (two ids for one note after a crash) gets a suffix: a
// recovery must never fail on a duplicate.
func opaqueTarget(part, p, name, outDir string, k crypt.Key) (dst string, mtime time.Time, ok bool) {
	if !vault.IsID(name) {
		return "", time.Time{}, false
	}
	rel := ""
	switch part {
	case "vault":
		if filepath.Base(filepath.Dir(p)) != name[:2] {
			return "", time.Time{}, false
		}
		f, err := os.Open(p)
		if err != nil {
			return "", time.Time{}, false
		}
		defer func() { _ = f.Close() }()
		fi, err := f.Stat()
		if err != nil {
			return "", time.Time{}, false
		}
		info, err := crypt.Inspect(f, fi.Size(), k)
		if err != nil || info.Meta.Path == "" {
			return "", time.Time{}, false
		}
		clean, err := vault.Rel(info.Meta.Path)
		if err != nil {
			return "", time.Time{}, false
		}
		rel, mtime = clean, info.Meta.MTime
	case "trash":
		b, err := os.ReadFile(p + ".json")
		if err != nil {
			return "", time.Time{}, false
		}
		if crypt.IsEncrypted(b) {
			if b, err = crypt.Open(k, b); err != nil {
				return "", time.Time{}, false
			}
		}
		var e struct {
			OrigPath string `json:"origPath"`
		}
		if json.Unmarshal(b, &e) != nil || e.OrigPath == "" {
			rel = name + ".md"
		} else {
			rel = strings.ReplaceAll(e.OrigPath, "/", "_")
		}
	default:
		return "", time.Time{}, false
	}
	dst = filepath.Join(outDir, part, filepath.FromSlash(rel))
	if _, err := os.Lstat(dst); err == nil {
		dst += ".conflict-" + name[:8]
	}
	return dst, mtime, true
}

func decryptCopy(src, dst string, k crypt.Key) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	var hdr [6]byte
	hn, _ := io.ReadFull(in, hdr[:])
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return err
	}
	var r io.Reader = in
	if crypt.IsEncrypted(hdr[:hn]) {
		dr, derr := crypt.NewReader(in, k)
		if derr != nil {
			return derr
		}
		r = dr
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(dst) // never leave a partial plaintext file behind
		}
	}()
	_, err = io.Copy(out, r)
	return err
}
