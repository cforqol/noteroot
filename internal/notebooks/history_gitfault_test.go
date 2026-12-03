package notebooks

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// failingGit puts a git wrapper first on PATH that exits non-zero when
// the named subcommand is used and otherwise runs the real git.
func failingGit(t *testing.T, subcommand string) {
	t.Helper()
	real, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git binary missing")
	}
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a in \"$@\"; do\n  if [ \"$a\" = \"" + subcommand + "\" ]; then echo injected failure >&2; exit 3; fi\ndone\nexec " + real + " \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func TestArchiveHistoryKeepsOldRepoWhenBundlingFails(t *testing.T) {
	l, k := historyFixture(t)
	failingGit(t, "bundle")
	done, err := ArchiveHistory(context.Background(), l, k)
	if err == nil || done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if _, serr := os.Stat(l.HistoryArchive()); serr == nil {
		t.Fatal("a failed bundle must not leave an archive")
	}
	ents, _ := os.ReadDir(l.History())
	if len(ents) != 0 {
		t.Fatalf("temp file left behind: %v", ents)
	}
	oldRepoIntact(t, l)
}

func TestArchiveHistoryReportsAFailedReinitAndRecovers(t *testing.T) {
	l, k := historyFixture(t)
	orig := os.Getenv("PATH")
	failingGit(t, "init")
	if _, err := ArchiveHistory(context.Background(), l, k); err == nil {
		t.Fatal("a failed git init must be reported")
	}
	// The archive was written (and the old repo removed) first; once git
	// works again a retry finishes the swap and leaves the archive alone.
	archive, err := os.ReadFile(l.HistoryArchive())
	if err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	t.Setenv("PATH", orig)
	done, err := ArchiveHistory(context.Background(), l, k)
	if err != nil || !done {
		t.Fatalf("retry: done=%v err=%v", done, err)
	}
	if after, _ := os.ReadFile(l.HistoryArchive()); string(after) != string(archive) {
		t.Fatal("archive changed during recovery")
	}
}
