package notebooks

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"noteroot/internal/crypt"
	"noteroot/internal/git"
)

// Git history and encryption at rest.
//
// Commits made before encryption was switched on hold plaintext, and git
// objects cannot be encrypted in place. Instead of rewriting history, the
// whole old history is bundled, written as one encrypted archive, and the
// vault's repository is replaced by a fresh one whose first commit holds
// the (already encrypted) files. Turning encryption off decrypts the
// archive back to an ordinary bundle, so nothing is lost either way.

const (
	// HistoryDir is the app-dir folder holding the archive.
	HistoryDir = "history"
	// HistoryArchiveName is the archive file inside HistoryDir.
	HistoryArchiveName = "pre-encryption.bundle"
	// HistoryArchiveMarker is the subject of the fresh repo's first commit.
	HistoryArchiveMarker = "noteroot: history before encryption archived"

	// HistoryArchive2Name holds the history of a notebook that was already
	// encrypted when its file names were hidden (#218): that history lists
	// the old plain names in its trees. The first archive is never
	// overwritten: it is the only copy of the plaintext era.
	HistoryArchive2Name = "pre-opaque-layout.bundle"
	// HistoryArchive2Marker is the subject of the repo's first commit after it.
	HistoryArchive2Marker = "noteroot: history before names were hidden archived"
)

// History is the directory holding the archived pre-encryption history.
func (l Layout) History() string { return filepath.Join(l.root, AppDir, HistoryDir) }

// HistoryArchive is the path of the archived history bundle.
func (l Layout) HistoryArchive() string { return filepath.Join(l.History(), HistoryArchiveName) }

// HistoryArchive2 is the path of the second archive (see HistoryArchive2Name).
func (l Layout) HistoryArchive2() string { return filepath.Join(l.History(), HistoryArchive2Name) }

// liveArchive reports whether path is an encrypted archive: after a
// decrypt the same path holds an ordinary bundle, which is not one.
func liveArchive(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	var hdr [6]byte
	n, _ := io.ReadFull(f, hdr[:])
	return crypt.IsEncrypted(hdr[:n])
}

// archiveTarget picks where the next archive goes. The first goes to the
// primary file; once that holds an encrypted archive, the next (a notebook
// whose names are hidden after it was encrypted) goes to the second, so
// the plaintext-era history is never overwritten.
//
// Without a repository the run is finishing a swap a crash interrupted, so
// the target is the newest archive that exists, never a new one.
func archiveTarget(l Layout, repoExists bool) (path, marker string) {
	if !repoExists {
		if liveArchive(l.HistoryArchive2()) {
			return l.HistoryArchive2(), HistoryArchive2Marker
		}
		return l.HistoryArchive(), HistoryArchiveMarker
	}
	if liveArchive(l.HistoryArchive2()) || liveArchive(l.HistoryArchive()) {
		return l.HistoryArchive2(), HistoryArchive2Marker
	}
	return l.HistoryArchive(), HistoryArchiveMarker
}

// ArchiveHistory moves the vault's existing git history into an encrypted
// archive and starts a fresh repository. It reports whether it did
// anything and is safe to repeat after a crash:
//
//   - the archive is written to a temp file, read back and checked against
//     the plaintext hash, and only then renamed into place;
//   - the old repository is removed only after that;
//   - if the old repository is already gone (a crash after removal), only
//     the new one is created and the archive, now the sole copy of the
//     history, is left alone.
func ArchiveHistory(ctx context.Context, l Layout, k crypt.Key) (bool, error) {
	gitDir := filepath.Join(l.Vault(), ".git")
	_, statErr := os.Stat(gitDir)
	archive, marker := archiveTarget(l, statErr == nil)
	if _, err := os.Stat(gitDir); err != nil {
		if !os.IsNotExist(err) {
			return false, err
		}
		// No repo. If an archive exists we crashed between removing the old
		// repository and creating the new one: finish the swap.
		if _, aerr := os.Stat(archive); aerr == nil {
			return true, resetRepo(ctx, l, marker)
		}
		return false, nil
	}
	subject, hasHistory := git.HeadSubject(ctx, l.Vault())
	if hasHistory && (subject == HistoryArchiveMarker || subject == HistoryArchive2Marker) {
		return false, nil // already converted
	}
	if !hasHistory {
		if _, err := os.Stat(archive); err != nil {
			return false, nil // never committed: nothing to preserve
		}
		// Archive exists but the replacement repo does not: finish the swap.
		return true, resetRepo(ctx, l, marker)
	}
	if err := writeHistoryArchive(ctx, l, k, archive); err != nil {
		return false, err
	}
	return true, resetRepo(ctx, l, marker)
}

func resetRepo(ctx context.Context, l Layout, marker string) error {
	if err := os.RemoveAll(filepath.Join(l.Vault(), ".git")); err != nil {
		return fmt.Errorf("remove old repository: %w", err)
	}
	if err := git.Init(ctx, l.Vault()); err != nil {
		return err
	}
	return git.CommitAll(ctx, l.Vault(), marker)
}

func writeHistoryArchive(ctx context.Context, l Layout, k crypt.Key, dest string) (err error) {
	if err := os.MkdirAll(l.History(), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(l.History(), ".archive-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName) // no-op once renamed
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}

	want := sha256.New()
	w, err := crypt.NewWriter(tmp, k)
	if err != nil {
		return err
	}
	if err := git.Bundle(ctx, l.Vault(), io.MultiWriter(w, want)); err != nil {
		return fmt.Errorf("bundle history: %w", err)
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := tmp.Sync(); err != nil {
		return err
	}

	// Read it back through the decryptor before the old repo may go.
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return err
	}
	r, err := crypt.NewReader(tmp, k)
	if err != nil {
		return err
	}
	got := sha256.New()
	if _, err := io.Copy(got, r); err != nil {
		return fmt.Errorf("verify archive: %w", err)
	}
	if string(got.Sum(nil)) != string(want.Sum(nil)) {
		return errors.New("verify archive: content hash mismatch")
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dest); err != nil {
		return err
	}
	if d, derr := os.Open(l.History()); derr == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

// RestoreHistory decrypts the archive back into an ordinary git bundle at
// the same path (used when encryption is turned off). It reports whether
// a change was made; a missing archive is not an error.
func RestoreHistory(l Layout, k crypt.Key) (bool, error) {
	any := false
	for _, p := range []string{l.HistoryArchive(), l.HistoryArchive2()} {
		changed, err := crypt.ConvertFile(p, k, false)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return any, err
		}
		any = any || changed
	}
	return any, nil
}
