package git

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestLogFilePagesOlderAndDiffAgainstParent(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	var hashes []string
	for _, body := range []string{"one\n", "two\n", "three\n"} {
		if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "a.md")
		run("commit", "-q", "-m", "c "+strings.TrimSpace(body))
		hashes = append(hashes, run("rev-parse", "HEAD"))
	}
	ctx := context.Background()
	first, more, err := LogFile(ctx, dir, "a.md", 1, "")
	if err != nil || len(first) != 1 || first[0].Hash != hashes[2] || !more {
		t.Fatalf("first page = %v %v %v", first, more, err)
	}
	next, _, err := LogFile(ctx, dir, "a.md", 1, first[0].Hash)
	if err != nil || len(next) != 1 || next[0].Hash != hashes[1] {
		t.Fatalf("next page must be older: %v %v", next, err)
	}
	d, err := DiffFile(ctx, dir, "a.md", hashes[1]+"^", hashes[1])
	if err != nil || !strings.Contains(d, "+two") {
		t.Fatalf("diff against parent: %q %v", d, err)
	}
	d, err = DiffFile(ctx, dir, "a.md", hashes[0]+"^", hashes[0])
	if err != nil || !strings.Contains(d, "+one") {
		t.Fatalf("diff of the root commit: %q %v", d, err)
	}
}

func TestShowFileReadsAnOldVersionWithoutTouchingHistory(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	var hashes []string
	for _, body := range []string{"one\n", "two\n"} {
		if err := os.WriteFile(filepath.Join(dir, "a.md"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		run("add", "a.md")
		run("commit", "-q", "-m", "c")
		hashes = append(hashes, run("rev-parse", "HEAD"))
	}
	got, err := ShowFile(context.Background(), dir, "a.md", hashes[0])
	if err != nil || got != "one\n" {
		t.Fatalf("ShowFile = %q %v", got, err)
	}
	if run("rev-parse", "HEAD") != hashes[1] {
		t.Fatal("HEAD moved")
	}
}

func TestShowFileRefusesWhatIsNotABlob(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) string {
		c := exec.Command("git", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("init", "-q")
	_ = os.MkdirAll(filepath.Join(dir, "d"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "d", "x.md"), []byte("x\n"), 0o644)
	run("add", "-A")
	run("commit", "-q", "-m", "c")
	h := run("rev-parse", "HEAD")
	for _, p := range []string{"d", "d/", ".", ""} {
		if out, err := ShowFile(context.Background(), dir, p, h); err == nil {
			t.Errorf("ShowFile(%q) = %q, want an error (a tree listing leaks names)", p, out)
		}
	}
}
