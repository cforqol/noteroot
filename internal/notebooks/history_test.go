package notebooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/git"
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git binary missing")
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// historyFixture is a notebook whose vault repo has two plaintext commits.
func historyFixture(t *testing.T) (Layout, crypt.Key) {
	t.Helper()
	requireGit(t)
	l := NewLayout(filepath.Join(t.TempDir(), "nb"))
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	if err := git.Init(context.Background(), l.Vault()); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(l.Vault(), "a.md"), []byte("v1 TOP-SECRET"), 0o644)
	if err := git.CommitAll(context.Background(), l.Vault(), "c1"); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(l.Vault(), "a.md"), []byte("v2 TOP-SECRET"), 0o644)
	if err := git.CommitAll(context.Background(), l.Vault(), "c2"); err != nil {
		t.Fatal(err)
	}
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{5}, 32))
	return l, k
}

// gitDirHasPlaintext scans every file under the vault's .git.
func gitDirHasPlaintext(t *testing.T, l Layout, needle string) bool {
	t.Helper()
	found := false
	_ = filepath.WalkDir(filepath.Join(l.Vault(), ".git"), func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(needle)) {
				found = true
			}
		}
		return nil
	})
	return found
}

func TestArchiveHistoryReplacesRepoAndEncryptsOldHistory(t *testing.T) {
	l, k := historyFixture(t)
	// Content files are converted first, as the real flow does.
	_ = os.WriteFile(filepath.Join(l.Vault(), "a.md"), mustSeal(t, k, "v3 TOP-SECRET"), 0o644)

	done, err := ArchiveHistory(context.Background(), l, k)
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}

	// New repo: exactly one commit, the marker, holding ciphertext only.
	if n := strings.Count(strings.TrimSpace(gitOut(t, l.Vault(), "log", "--format=%s")), "\n") + 1; n != 1 {
		t.Fatalf("new repo has %d commits", n)
	}
	if s, _ := git.HeadSubject(context.Background(), l.Vault()); s != HistoryArchiveMarker {
		t.Fatalf("head = %q", s)
	}
	if gitDirHasPlaintext(t, l, "TOP-SECRET") {
		t.Fatal("old plaintext objects still present under vault/.git")
	}

	// Archive: encrypted at rest, no plaintext, 0600.
	raw, err := os.ReadFile(l.HistoryArchive())
	if err != nil {
		t.Fatal(err)
	}
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("archive is not ciphertext")
	}
	if fi, _ := os.Stat(l.HistoryArchive()); fi.Mode().Perm() != 0o600 {
		t.Fatalf("archive mode %v", fi.Mode().Perm())
	}
	ents, _ := os.ReadDir(l.History())
	if len(ents) != 1 {
		t.Fatalf("temp files left in history dir: %v", ents)
	}

	// Idempotent: a second run changes nothing.
	before := raw
	done, err = ArchiveHistory(context.Background(), l, k)
	if err != nil || done {
		t.Fatalf("rerun done=%v err=%v", done, err)
	}
	if after, _ := os.ReadFile(l.HistoryArchive()); !bytes.Equal(after, before) {
		t.Fatal("archive rewritten by a no-op run")
	}

	// Restoring yields a valid bundle that carries the old plaintext history.
	changed, err := RestoreHistory(l, k)
	if err != nil || !changed {
		t.Fatalf("restore changed=%v err=%v", changed, err)
	}
	out := gitOut(t, l.Vault(), "bundle", "verify", l.HistoryArchive())
	if !strings.Contains(out, "okay") {
		t.Fatalf("bundle verify: %s", out)
	}
	clone := filepath.Join(t.TempDir(), "clone")
	gitOut(t, t.TempDir(), "clone", "-q", l.HistoryArchive(), clone)
	if log := gitOut(t, clone, "log", "--format=%s"); !strings.Contains(log, "c1") || !strings.Contains(log, "c2") {
		t.Fatalf("restored history: %s", log)
	}
	if changed, err := RestoreHistory(l, k); err != nil || changed {
		t.Fatalf("second restore changed=%v err=%v", changed, err)
	}
}

func mustSeal(t *testing.T, k crypt.Key, s string) []byte {
	t.Helper()
	b, err := crypt.Seal(k, []byte(s))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestArchiveHistoryResumesAfterCrashBeforeReinit(t *testing.T) {
	l, k := historyFixture(t)
	if _, err := ArchiveHistory(context.Background(), l, k); err != nil {
		t.Fatal(err)
	}
	archive, _ := os.ReadFile(l.HistoryArchive())

	// Crash window: the archive exists but the repo was removed before the
	// new one was created. The archive is the only copy of the history and
	// must not be replaced by an (empty) re-archive.
	if err := os.RemoveAll(filepath.Join(l.Vault(), ".git")); err != nil {
		t.Fatal(err)
	}
	done, err := ArchiveHistory(context.Background(), l, k)
	if err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if after, _ := os.ReadFile(l.HistoryArchive()); !bytes.Equal(after, archive) {
		t.Fatal("archive was overwritten during recovery")
	}
	if s, ok := git.HeadSubject(context.Background(), l.Vault()); !ok || s != HistoryArchiveMarker {
		t.Fatalf("repo not recreated: %q %v", s, ok)
	}
}

func TestArchiveHistoryRebuildsStaleArchiveWhileOldRepoStillExists(t *testing.T) {
	l, k := historyFixture(t)
	_ = os.MkdirAll(l.History(), 0o755)
	_ = os.WriteFile(l.HistoryArchive(), []byte("stale partial"), 0o600)
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || !done {
		t.Fatalf("done=%v err=%v", done, err)
	}
	if _, err := RestoreHistory(l, k); err != nil {
		t.Fatalf("archive not valid after rebuild: %v", err)
	}
}

func TestArchiveHistoryWithoutRepoOrCommits(t *testing.T) {
	requireGit(t)
	l := NewLayout(filepath.Join(t.TempDir(), "nb"))
	_ = os.MkdirAll(l.Vault(), 0o755)
	var k crypt.Key
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || done {
		t.Fatalf("no repo: done=%v err=%v", done, err)
	}
	if _, err := os.Stat(l.HistoryArchive()); err == nil {
		t.Fatal("archive created for a notebook without history")
	}
	// A repo that never committed has nothing to archive either.
	if err := git.Init(context.Background(), l.Vault()); err != nil {
		t.Fatal(err)
	}
	if done, err := ArchiveHistory(context.Background(), l, k); err != nil || done {
		t.Fatalf("unborn repo: done=%v err=%v", done, err)
	}
}

func TestRestoreHistoryErrors(t *testing.T) {
	l, k := historyFixture(t)
	if changed, err := RestoreHistory(l, k); err != nil || changed {
		t.Fatalf("no archive: %v %v", changed, err)
	}
	if _, err := ArchiveHistory(context.Background(), l, k); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(l.HistoryArchive())
	var wrong crypt.Key
	if _, err := RestoreHistory(l, wrong); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	if after, _ := os.ReadFile(l.HistoryArchive()); !bytes.Equal(after, before) {
		t.Fatal("archive modified by a failed restore")
	}
}
