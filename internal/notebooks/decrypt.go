package notebooks

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"noteroot/internal/crypt"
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
