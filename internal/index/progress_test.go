package index

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"noteroot/internal/vault"
)

func openVault(t *testing.T, root string) (*vault.Vault, *Index) {
	t.Helper()
	return vault.Open(root), openTestIndex(t)
}

type progressCalls struct {
	mu    sync.Mutex
	calls [][2]int
}

func (p *progressCalls) fn(done, total int) {
	p.mu.Lock()
	p.calls = append(p.calls, [2]int{done, total})
	p.mu.Unlock()
}

func TestUpdate_reportsProgressToTheContextCallback(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 5; i++ {
		writeNote(t, root, fmt.Sprintf("n%d.md", i), "body\n")
	}
	v, idx := openVault(t, root)

	var p progressCalls
	if _, err := idx.Update(WithProgress(context.Background(), p.fn), v); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) == 0 {
		t.Fatal("no progress reported")
	}
	last := p.calls[len(p.calls)-1]
	if last != [2]int{5, 5} {
		t.Errorf("last progress = %v, want [5 5]", last)
	}
	for i := 1; i < len(p.calls); i++ {
		if p.calls[i][0] < p.calls[i-1][0] {
			t.Errorf("progress went backwards: %v", p.calls)
		}
		if p.calls[i][1] != 5 {
			t.Errorf("total = %d, want 5", p.calls[i][1])
		}
	}
}

func TestBuild_reportsProgressToTheContextCallback(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 3; i++ {
		writeNote(t, root, fmt.Sprintf("n%d.md", i), "body\n")
	}
	v, idx := openVault(t, root)

	var p progressCalls
	if _, err := idx.Build(WithProgress(context.Background(), p.fn), v); err != nil {
		t.Fatal(err)
	}
	if len(p.calls) == 0 || p.calls[len(p.calls)-1] != [2]int{3, 3} {
		t.Errorf("progress = %v, want ending at [3 3]", p.calls)
	}
}

func TestUpdate_withoutProgressCallbackStillWorks(t *testing.T) {
	root := t.TempDir()
	writeNote(t, root, "a.md", "x\n")
	v, idx := openVault(t, root)
	if _, err := idx.Update(context.Background(), v); err != nil {
		t.Fatal(err)
	}
}

// An interrupted build leaves no partial rows: the batch commits in one
// transaction, so a cancelled first build reads as an empty index and the
// next Update indexes everything (#222 criterion 6).
func TestUpdate_cancelledBuildLeavesNoPartialIndex(t *testing.T) {
	root := t.TempDir()
	for i := 0; i < 20; i++ {
		writeNote(t, root, fmt.Sprintf("n%02d.md", i), "word\n")
	}
	v, idx := openVault(t, root)

	ctx, cancel := context.WithCancel(context.Background())
	ctx = WithProgress(ctx, func(done, _ int) {
		if done == 7 {
			cancel()
		}
	})
	if _, err := idx.Update(ctx, v); err == nil {
		t.Fatal("cancelled Update returned no error")
	}
	var cnt int
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM docs`).Scan(&cnt); err != nil || cnt != 0 {
		t.Fatalf("docs after cancelled build = %d (%v), want 0", cnt, err)
	}
	if _, err := idx.Update(context.Background(), v); err != nil {
		t.Fatal(err)
	}
	if err := idx.db.QueryRow(`SELECT COUNT(*) FROM docs`).Scan(&cnt); err != nil || cnt != 20 {
		t.Fatalf("docs after restart = %d (%v), want 20", cnt, err)
	}
}

func TestWithProgress_nilCallbackLeavesTheContextAlone(t *testing.T) {
	ctx := context.Background()
	if got := WithProgress(ctx, nil); got != ctx {
		t.Error("a nil callback must not wrap the context")
	}
}
