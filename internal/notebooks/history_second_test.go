package notebooks

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/git"
)

// archivedTwice returns a notebook archived once (as enabling encryption
// does) and then commits made in the fresh repo (a notebook in use).
func archivedTwice(t *testing.T) (Layout, crypt.Key) {
	t.Helper()
	l, k := historyFixture(t)
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || !done {
		t.Fatalf("first archive: %v %v", done, err)
	}
	_ = os.WriteFile(filepath.Join(l.Vault(), "b.md"), []byte("later"), 0o644)
	if err := git.CommitAll(context.Background(), l.Vault(), "noteroot: alice write b.md"); err != nil {
		t.Fatal(err)
	}
	return l, k
}

// #218: hiding the names of a notebook that was already encrypted archives
// its history again, without touching the first archive: that one is the
// only copy of the plaintext era.
func TestSecondArchiveNeverOverwritesTheFirst(t *testing.T) {
	l, k := archivedTwice(t)
	first, _ := os.ReadFile(l.HistoryArchive())
	if !crypt.IsEncrypted(first) {
		t.Fatal("precondition: encrypted first archive")
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || !done {
		t.Fatalf("second archive: %v %v", done, err)
	}
	if after, _ := os.ReadFile(l.HistoryArchive()); !bytes.Equal(after, first) {
		t.Fatal("the first archive was overwritten")
	}
	second, err := os.ReadFile(l.HistoryArchive2())
	if err != nil || !crypt.IsEncrypted(second) {
		t.Fatalf("second archive: %v", err)
	}
	if s, ok := git.HeadSubject(context.Background(), l.Vault()); !ok || s != HistoryArchive2Marker {
		t.Fatalf("repo not reset: %q %v", s, ok)
	}
	// Run again: already converted, nothing happens.
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || done {
		t.Fatalf("third run: %v %v", done, err)
	}
}

func TestSecondArchiveResumesAfterACrashBeforeReinit(t *testing.T) {
	l, k := archivedTwice(t)
	if _, err := ArchiveHistory(context.Background(), l, k); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(l.HistoryArchive())
	second, _ := os.ReadFile(l.HistoryArchive2())
	if err := os.RemoveAll(filepath.Join(l.Vault(), ".git")); err != nil {
		t.Fatal(err)
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || !done {
		t.Fatalf("resume: %v %v", done, err)
	}
	if a, _ := os.ReadFile(l.HistoryArchive()); !bytes.Equal(a, first) {
		t.Fatal("first archive changed during recovery")
	}
	if a, _ := os.ReadFile(l.HistoryArchive2()); !bytes.Equal(a, second) {
		t.Fatal("second archive changed during recovery")
	}
	if s, _ := git.HeadSubject(context.Background(), l.Vault()); s != HistoryArchive2Marker {
		t.Fatalf("subject = %q", s)
	}
}

// After a decrypt the first archive path holds a plain bundle; enabling
// encryption again starts over with a first archive, not a second.
func TestAnArchiveRestoredToPlainIsNotLive(t *testing.T) {
	l, k := archivedTwice(t)
	if _, err := RestoreHistory(l, k); err != nil {
		t.Fatal(err)
	}
	plain, _ := os.ReadFile(l.HistoryArchive())
	if crypt.IsEncrypted(plain) || !strings.HasPrefix(string(plain), "# v2 git bundle") {
		t.Fatalf("restore did not produce a plain bundle: %q", plain[:min(20, len(plain))])
	}
	if path, marker := archiveTarget(l, true); path != l.HistoryArchive() || marker != HistoryArchiveMarker {
		t.Fatalf("target after a decrypt = %s %s", path, marker)
	}
}

func TestRestoreHistoryRestoresBothArchives(t *testing.T) {
	l, k := archivedTwice(t)
	if _, err := ArchiveHistory(context.Background(), l, k); err != nil {
		t.Fatal(err)
	}
	changed, err := RestoreHistory(l, k)
	if err != nil || !changed {
		t.Fatalf("RestoreHistory = %v %v", changed, err)
	}
	for _, p := range []string{l.HistoryArchive(), l.HistoryArchive2()} {
		b, err := os.ReadFile(p)
		if err != nil || crypt.IsEncrypted(b) || !strings.HasPrefix(string(b), "# v2 git bundle") {
			t.Fatalf("%s not restored: %v", filepath.Base(p), err)
		}
	}
	// Nothing left to restore.
	if changed, err := RestoreHistory(l, k); err != nil || changed {
		t.Fatalf("second restore = %v %v", changed, err)
	}
}

func TestLiveArchiveOfAMissingFile(t *testing.T) {
	if liveArchive(filepath.Join(t.TempDir(), "nope")) {
		t.Fatal("a missing file is not a live archive")
	}
}
