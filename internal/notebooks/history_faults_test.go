package notebooks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/git"
)

func oldRepoIntact(t *testing.T, l Layout) {
	t.Helper()
	if s, ok := git.HeadSubject(context.Background(), l.Vault()); !ok || s != "c2" {
		t.Fatalf("old repository damaged: %q %v", s, ok)
	}
}

func TestArchiveHistoryKeepsOldRepoWhenArchiveCannotBeWritten(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not apply to root")
	}
	l, k := historyFixture(t)

	// The app dir is read-only: the history dir cannot be created.
	if err := os.Chmod(l.App(), 0o500); err != nil {
		t.Fatal(err)
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err == nil || done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	oldRepoIntact(t, l)

	// The history dir exists but is read-only: the temp file cannot be created.
	_ = os.Chmod(l.App(), 0o755)
	_ = os.MkdirAll(l.History(), 0o700)
	if err := os.Chmod(l.History(), 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(l.History(), 0o700) }()
	if done, err := ArchiveHistory(context.Background(), l, k); err == nil || done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	oldRepoIntact(t, l)
}

func TestArchiveHistoryKeepsOldRepoWhenArchiveCannotBeRenamedIntoPlace(t *testing.T) {
	l, k := historyFixture(t)
	// A non-empty directory squats on the archive path.
	if err := os.MkdirAll(filepath.Join(l.HistoryArchive(), "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err == nil || done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	oldRepoIntact(t, l)
	ents, _ := os.ReadDir(l.History())
	if len(ents) != 1 {
		t.Fatalf("temp file left behind: %v", ents)
	}
}

func TestArchiveHistoryRejectsAnUnusableGitDir(t *testing.T) {
	l, k := historyFixture(t)
	// .git exists but is not a repository.
	if err := os.RemoveAll(filepath.Join(l.Vault(), ".git")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(l.Vault(), ".git"), []byte("gitdir: /nonexistent"), 0o644); err != nil {
		t.Fatal(err)
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || done {
		t.Fatalf("no readable history and no archive: done=%v err=%v", done, err)
	}
}
