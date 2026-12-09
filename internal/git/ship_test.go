package git

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	gitOut(t, dir, "add", "-A")
	gitOut(t, dir, "commit", "-q", "-m", msg)
}

func bundleToFile(t *testing.T, dir, base string) string {
	t.Helper()
	var buf bytes.Buffer
	if err := BundleRange(context.Background(), dir, base, &buf); err != nil {
		t.Fatalf("BundleRange(%q): %v", base, err)
	}
	p := filepath.Join(t.TempDir(), "b.bundle")
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestHeadReportsCommitAndBranch(t *testing.T) {
	dir := initRepo(t)
	if _, _, err := Head(context.Background(), dir); !errors.Is(err, ErrNoHistory) {
		t.Fatalf("empty repo: err = %v, want ErrNoHistory", err)
	}
	writeFile(t, dir, "a.md", "one")
	commitAll(t, dir, "one")
	head, branch, err := Head(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	if head != gitOut(t, dir, "rev-parse", "HEAD") || branch != gitOut(t, dir, "symbolic-ref", "--short", "HEAD") {
		t.Errorf("head %q branch %q", head, branch)
	}
}

func TestIsAncestor(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "one")
	commitAll(t, dir, "one")
	first := gitOut(t, dir, "rev-parse", "HEAD")
	writeFile(t, dir, "a.md", "two")
	commitAll(t, dir, "two")
	second := gitOut(t, dir, "rev-parse", "HEAD")
	ctx := context.Background()
	if !IsAncestor(ctx, dir, first, second) || !IsAncestor(ctx, dir, second, second) {
		t.Error("an ancestor was not recognised")
	}
	if IsAncestor(ctx, dir, second, first) {
		t.Error("a descendant was taken for an ancestor")
	}
	if IsAncestor(ctx, dir, "0123456789012345678901234567890123456789", second) {
		t.Error("an unknown commit was taken for an ancestor")
	}
}

func TestBundleChainRestoresHistory(t *testing.T) {
	src := initRepo(t)
	writeFile(t, src, "a.md", "one")
	commitAll(t, src, "one")
	b1 := bundleToFile(t, src, "")
	h1 := gitOut(t, src, "rev-parse", "HEAD")
	writeFile(t, src, "b.md", "two")
	commitAll(t, src, "two")
	b2 := bundleToFile(t, src, h1)
	h2 := gitOut(t, src, "rev-parse", "HEAD")
	writeFile(t, src, "c.md", "three")
	commitAll(t, src, "three")
	b3 := bundleToFile(t, src, h2)
	_, branch, _ := Head(context.Background(), src)

	dst := t.TempDir()
	if err := Init(context.Background(), dst); err != nil {
		t.Fatal(err)
	}
	if err := UnbundleChain(context.Background(), dst, branch, []string{b1, b2, b3}); err != nil {
		t.Fatal(err)
	}
	if got, want := gitOut(t, dst, "rev-parse", "HEAD"), gitOut(t, src, "rev-parse", "HEAD"); got != want {
		t.Errorf("head = %s, want %s", got, want)
	}
	if got := commitCount(t, dst); got != "3" {
		t.Errorf("commits = %s, want 3", got)
	}
	if gitOut(t, dst, "status", "--porcelain") == "" {
		t.Error("restore must leave the working files to the caller (tree empty -> deletions shown)")
	}
	if out := gitOut(t, dst, "for-each-ref", "refs/import/"); out != "" {
		t.Errorf("staging refs left behind: %s", out)
	}
}

func TestUnbundleChainRefusesAnOutOfOrderChain(t *testing.T) {
	src := initRepo(t)
	writeFile(t, src, "a.md", "one")
	commitAll(t, src, "one")
	h1 := gitOut(t, src, "rev-parse", "HEAD")
	writeFile(t, src, "b.md", "two")
	commitAll(t, src, "two")
	b2 := bundleToFile(t, src, h1) // needs h1, which dst lacks
	dst := t.TempDir()
	_ = Init(context.Background(), dst)
	if err := UnbundleChain(context.Background(), dst, "main", []string{b2}); err == nil {
		t.Fatal("a bundle with a missing prerequisite was applied")
	}
	if exec.Command("git", "-C", dst, "rev-parse", "--verify", "HEAD").Run() == nil {
		t.Error("a failed restore left a HEAD behind")
	}
}

func TestUnbundleChainKeepsExistingHistory(t *testing.T) {
	src := initRepo(t)
	writeFile(t, src, "a.md", "one")
	commitAll(t, src, "one")
	b := bundleToFile(t, src, "")
	dst := initRepo(t)
	writeFile(t, dst, "x.md", "mine")
	commitAll(t, dst, "mine")
	before := gitOut(t, dst, "rev-parse", "HEAD")
	if err := UnbundleChain(context.Background(), dst, "main", []string{b}); !errors.Is(err, ErrHistoryExists) {
		t.Fatalf("err = %v, want ErrHistoryExists", err)
	}
	if gitOut(t, dst, "rev-parse", "HEAD") != before {
		t.Error("local history was changed")
	}
}

func TestBundleRangeOfAnEmptyRepo(t *testing.T) {
	dir := initRepo(t)
	if err := BundleRange(context.Background(), dir, "", &bytes.Buffer{}); !errors.Is(err, ErrNoHistory) {
		t.Fatalf("err = %v, want ErrNoHistory", err)
	}
}

func TestUnbundleChainRejectsAHostileBranchName(t *testing.T) {
	src := initRepo(t)
	writeFile(t, src, "a.md", "one")
	commitAll(t, src, "one")
	b := bundleToFile(t, src, "")
	dst := t.TempDir()
	_ = Init(context.Background(), dst)
	for _, name := range []string{strings.Repeat(".", 2) + "/up", "a..b", "-f", "x y", ""} {
		if err := UnbundleChain(context.Background(), dst, name, []string{b}); err == nil {
			t.Errorf("branch %q accepted", name)
		}
	}
}

func TestOnCommitFiresOncePerCommitAndNotForACleanTree(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "hi\n")
	f := New(dir, testLogger())
	calls := 0
	f.SetOnCommit(func() { calls++ })
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"}) // nothing changed on disk
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Errorf("a clean tree fired the hook: calls = %d", calls)
	}
	_ = f.Close()
}

func TestOnCommitMayCallBackIntoTheFlusher(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "hi\n")
	f := New(dir, testLogger())
	f.SetOnCommit(func() { f.MarkDirty(Op{Action: "write"}) }) // would deadlock under f.mu
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	done := make(chan error, 1)
	go func() { done <- f.Flush() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hook deadlocked the flusher")
	}
	_ = f.Close()
}

func TestGateHoldsTheCommitUntilItOpens(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "hi\n")
	f := New(dir, testLogger())
	open := false
	f.SetGate(func() bool { return open })
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := commitCount(t, dir); got != "0" {
		t.Fatalf("a closed gate let a commit through: %s", got)
	}
	f.mu.Lock()
	held, armed := len(f.pending), f.timer != nil
	f.mu.Unlock()
	if held != 1 || !armed {
		t.Fatalf("pending %d, timer armed %v: the held commit must stay queued and be retried", held, armed)
	}
	open = true
	if err := f.Flush(); err != nil {
		t.Fatal(err)
	}
	if got := commitCount(t, dir); got != "1" {
		t.Errorf("commits = %s after the gate opened, want 1", got)
	}
	_ = f.Close()
}

func TestGateIsRespectedByClose(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "hi\n")
	var logs bytes.Buffer
	f := New(dir, slog.New(slog.NewTextHandler(&logs, nil)))
	f.SetGate(func() bool { return false })
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if got := commitCount(t, dir); got != "0" {
		t.Errorf("Close committed through a closed gate: %s", got)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("held marks at close are not reported: %s", logs.String())
	}
}

func TestGatedTimerKeepsRetrying(t *testing.T) {
	dir := initRepo(t)
	writeFile(t, dir, "a.md", "hi\n")
	f := New(dir, testLogger())
	f.window = 5 * time.Millisecond
	var mu sync.Mutex
	open := false
	f.SetGate(func() bool { mu.Lock(); defer mu.Unlock(); return open })
	f.MarkDirty(Op{Action: "write", Path: "a.md", Actor: "alice"})
	time.Sleep(30 * time.Millisecond) // several window expiries behind a closed gate
	mu.Lock()
	open = true
	mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for commitCount(t, dir) != "1" {
		if time.Now().After(deadline) {
			t.Fatal("the timer gave up while the gate was closed")
		}
		time.Sleep(5 * time.Millisecond)
	}
	_ = f.Close()
}
