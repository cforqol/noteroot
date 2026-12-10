package httpapi

import (
	"io/fs"
	"os"
	"path/filepath"

	"noteroot/internal/vault"
)

// A directory's mtime moves whenever an entry is added, removed or renamed
// in it, which is how a note appearing, vanishing, moving or being replaced
// by an atomic rename shows up without stat-ing every note (#221). An edit
// in place does not move it; the opened note is checked on its own
// (index.NoteChanged) and anything else waits for the TTL or the next
// search or mutation, as before.

// dirStamps records the mtime of every directory the vault walk would
// enter, keyed by its slash path ("" is the root). It reads directories
// only, never a note.
func dirStamps(root string) (map[string]int64, error) {
	out := map[string]int64{}
	err := filepath.WalkDir(root, func(abs string, d fs.DirEntry, err error) error {
		if err != nil {
			if abs == root {
				return err
			}
			return nil // gone mid-walk: its parent's mtime moved, so the next probe sees it
		}
		if !d.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(root, abs)
		if rerr != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			rel = ""
		} else if vault.Ignored(rel) {
			return fs.SkipDir
		}
		fi, ierr := d.Info()
		if ierr != nil {
			return nil
		}
		out[rel] = fi.ModTime().UnixNano()
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// dirsChanged reports whether any recorded directory is gone, no longer a
// directory, or has a different mtime. No snapshot counts as changed, so a
// notebook without one falls back to a scan instead of going stale. It
// costs one lstat per directory.
func dirsChanged(root string, stamps map[string]int64) bool {
	if stamps == nil {
		return true
	}
	for rel, want := range stamps {
		fi, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil || !fi.IsDir() || fi.ModTime().UnixNano() != want {
			return true
		}
	}
	return false
}
