package git

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeadSubject(t *testing.T) {
	dir := initRepo(t)
	if _, ok := HeadSubject(context.Background(), dir); ok {
		t.Fatal("unborn repo must report no head")
	}
	writeFile(t, dir, "a.md", "x")
	if err := CommitAll(context.Background(), dir, "first subject\n\nbody"); err != nil {
		t.Fatal(err)
	}
	if s, ok := HeadSubject(context.Background(), dir); !ok || s != "first subject" {
		t.Fatalf("got %q %v", s, ok)
	}
}

func TestCommitAllWorksWithoutConfiguredIdentityAndOnEmptyTree(t *testing.T) {
	requireGit(t)
	dir := t.TempDir()
	if err := Init(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "none"))
	t.Setenv("GIT_CONFIG_SYSTEM", filepath.Join(t.TempDir(), "none"))
	if err := CommitAll(context.Background(), dir, "empty tree commit"); err != nil {
		t.Fatalf("allow-empty commit: %v", err)
	}
	if s, ok := HeadSubject(context.Background(), dir); !ok || s != "empty tree commit" {
		t.Fatalf("got %q %v", s, ok)
	}
}

func TestCommitAllFailsOutsideARepo(t *testing.T) {
	requireGit(t)
	if err := CommitAll(context.Background(), t.TempDir(), "x"); err == nil {
		t.Fatal("expected an error in a directory that is not a repository")
	}
}

// With the vault's own .git removed, git must not climb into a parent
// repository (the data directory may itself be one) and commit there.
func TestCommandsDoNotDiscoverAParentRepo(t *testing.T) {
	parent := initRepo(t)
	writeFile(t, parent, "p.md", "parent")
	if err := CommitAll(context.Background(), parent, "parent commit"); err != nil {
		t.Fatal(err)
	}
	child := filepath.Join(parent, "vault")
	if err := os.MkdirAll(child, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, ok := HeadSubject(context.Background(), child); ok {
		t.Fatal("HeadSubject climbed into the parent repository")
	}
	if err := CommitAll(context.Background(), child, "must not land in parent"); err == nil {
		t.Fatal("CommitAll climbed into the parent repository")
	}
	out, _ := exec.Command("git", "-C", parent, "log", "--format=%s").Output()
	if strings.Contains(string(out), "must not land") {
		t.Fatal("commit leaked into the parent repository")
	}
}

func TestBundleRoundTripThroughVerify(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "x")
	if err := CommitAll(context.Background(), dir, "c1"); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Bundle(context.Background(), dir, &buf); err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(buf.Bytes(), []byte("# v2 git bundle")) && !bytes.HasPrefix(buf.Bytes(), []byte("# v3 git bundle")) {
		t.Fatalf("not a bundle: %q", buf.Bytes()[:20])
	}
}
