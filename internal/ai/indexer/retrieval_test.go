package indexer

import (
	"context"
	"errors"
	"testing"

	"noteroot/internal/ai/embed"
	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/store"
)

func TestReady_reflectsTheStateAsTypedErrors(t *testing.T) {
	e := newEnv(t, nil)
	if err := e.ix.Ready(); err != nil {
		t.Fatalf("starting state must be ready: %v", err)
	}
	for st, want := range map[State]error{StateStopped: ErrStopped, StateRefused: ErrRefused, StateLocked: ErrNotebookLocked} {
		e.ix.setState(st, "x")
		if err := e.ix.Ready(); !errors.Is(err, want) {
			t.Errorf("state %s: %v, want %v", st, err, want)
		}
	}
}

func TestSemantic_returnsHitsAndSurfacesAnEmbedderOutage(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha", "apple"))
	e.stub.Put("b.md", note("B", "beta", "banana"))
	e.mustReconcile()
	hits, err := e.ix.Semantic(context.Background(), "alpha apple", 5)
	if err != nil || len(hits) == 0 || hits[0].Path != "a.md" {
		t.Fatalf("hits = %v %v", hits, err)
	}
	if hits, _ := e.ix.Semantic(context.Background(), "alpha", 0); hits != nil {
		t.Error("k=0 must return nothing")
	}
	e.emb.kill()
	if _, err := e.ix.Semantic(context.Background(), "alpha", 5); !errors.Is(err, embed.ErrUnavailable) {
		t.Errorf("embedder down: %v", err)
	}
	e.ix.setState(StateLocked, "x")
	if _, err := e.ix.Semantic(context.Background(), "alpha", 5); !errors.Is(err, ErrNotebookLocked) {
		t.Errorf("locked: %v", err)
	}
}

func TestRevalidate_dropsAndPurgesLockedChangedAndGoneNotes(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("keep.md", note("K", "keep"))
	e.stub.Put("lock.md", note("L", "lock"))
	e.stub.Put("edit.md", note("E", "edit"))
	e.stub.Put("gone.md", note("G", "gone"))
	e.mustReconcile()
	var all []store.Chunk
	for _, p := range []string{"keep.md", "lock.md", "edit.md", "gone.md"} {
		cs, err := e.st.ChunksByPaths([]string{p})
		if err != nil || len(cs) == 0 {
			t.Fatalf("%s: %v %v", p, cs, err)
		}
		all = append(all, cs...)
	}
	e.stub.LockPath("lock.md")
	e.stub.Put("edit.md", note("E", "edited text"))
	e.stub.Remove("gone.md")
	got, err := e.ix.Revalidate(context.Background(), all)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Path != "keep.md" || got[0].Vec != nil {
		t.Fatalf("revalidated = %v", got)
	}
	left := e.chunkPaths()
	if len(left) != 2 || left[0] != "edit.md" || left[1] != "keep.md" {
		t.Errorf("purged paths wrong: still indexed %v (locked and gone purged, the changed note stays until re-read)", left)
	}
}

func TestRevalidate_refusesWhenNoterootIsUnreachableOrTheTokenIsRejected(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	cs, _ := e.st.ChunksByPaths([]string{"a.md"})
	e.stub.SetDown(true)
	if got, err := e.ix.Revalidate(context.Background(), cs); !errors.Is(err, nrclient.ErrUnavailable) || got != nil {
		t.Errorf("down: %v %v", got, err)
	}
	e.stub.SetDown(false)
	e.stub.ExpireToken()
	if _, err := e.ix.Revalidate(context.Background(), cs); !errors.Is(err, nrclient.ErrTokenRejected) {
		t.Errorf("expired token: %v", err)
	}
	if err := e.ix.Ready(); !errors.Is(err, ErrStopped) {
		t.Errorf("after a rejected token the indexer must be stopped: %v", err)
	}
}

func TestRevalidate_notebookLockPurgesEverything(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	cs, _ := e.st.ChunksByPaths([]string{"a.md"})
	e.stub.LockNotebook(true)
	if _, err := e.ix.Revalidate(context.Background(), cs); !errors.Is(err, ErrNotebookLocked) {
		t.Fatalf("err = %v", err)
	}
	if n := len(e.chunkPaths()); n != 0 {
		t.Errorf("%d paths still indexed after a notebook lock", n)
	}
}

func TestChunkAccessors(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	cs, err := e.ix.ChunksByPaths([]string{"a.md"})
	if err != nil || len(cs) == 0 {
		t.Fatalf("%v %v", cs, err)
	}
	byID, err := e.ix.ChunksByID([]int64{cs[0].ID})
	if err != nil || byID[cs[0].ID].Path != "a.md" {
		t.Errorf("%v %v", byID, err)
	}
}

func TestClassify_appliesNotebookWideVerdicts(t *testing.T) {
	e := newEnv(t, nil)
	e.stub.Put("a.md", note("A", "alpha"))
	e.mustReconcile()
	plain := errors.New("plain")
	if got := e.ix.Classify(plain); got != plain {
		t.Errorf("an unrelated error must pass through: %v", got)
	}
	_, err := e.ix.src.Raw(context.Background(), "work", "a.md", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	e.stub.LockNotebook(true)
	_, err = e.ix.src.Raw(context.Background(), "work", "a.md", "", 100)
	if got := e.ix.Classify(err); !errors.Is(got, ErrNotebookLocked) {
		t.Errorf("encryption lock: %v", got)
	}
	if n := len(e.chunkPaths()); n != 0 {
		t.Errorf("%d paths survive an encryption lock", n)
	}
	if err := e.ix.Ready(); !errors.Is(err, ErrNotebookLocked) {
		t.Errorf("state after classify: %v", err)
	}
}
