package httpapi

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/git"
)

func lastCommitSubject(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "log", "--format=%s", "-1").CombinedOutput()
	if err != nil {
		t.Fatalf("git log: %v\n%s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// #206: names are visible in `git log` of the vault, so an encrypted
// notebook's autocommit messages must carry the action and actor only.
func TestEncryptedNotebookCommitMessagesCarryNoPaths(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")

	touchVault(t, nb.Layout.Vault())
	srv.markGitDirty(nb, git.Op{Action: "move", Path: "secret-plans/q4-layoffs.md", Actor: "alice"})
	srv.flushGit()
	if got := lastCommitSubject(t, nb.Layout.Vault()); strings.Contains(got, "layoffs") || strings.Contains(got, "secret-plans") {
		t.Fatalf("commit subject leaks a path: %q", got)
	}
}

func TestPlainNotebookCommitMessagesKeepPaths(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	touchVault(t, nb.Layout.Vault())
	srv.markGitDirty(nb, git.Op{Action: "write", Path: "a.md", Actor: "alice"})
	srv.flushGit()
	if got := lastCommitSubject(t, nb.Layout.Vault()); !strings.Contains(got, "a.md") {
		t.Fatalf("plain notebook lost its path in the message: %q", got)
	}
}

// touchVault leaves something for git to commit.
func touchVault(t *testing.T, vault string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(vault, "touch.bin"), []byte(t.Name()), 0o644); err != nil {
		t.Fatal(err)
	}
}
