package objstore

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"
	"testing"
	"time"
)

func putStr(t *testing.T, st Store, key, body string) {
	t.Helper()
	if err := st.Put(context.Background(), key, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func getStr(t *testing.T, st Store, key string) string {
	t.Helper()
	rc, err := st.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(rc)
	return string(b)
}

func keysUnder(t *testing.T, st Store, prefix string) []string {
	t.Helper()
	var out []string
	token := ""
	for {
		pg, err := st.List(context.Background(), prefix, token, 2) // small pages: paging is exercised
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			out = append(out, it.Key)
		}
		if pg.Next == "" {
			break
		}
		token = pg.Next
	}
	sort.Strings(out)
	return out
}

func seed(t *testing.T, st Store) {
	putStr(t, st, "s1/old/vault/a.md", "A")
	putStr(t, st, "s1/old/vault/dir/b.md", "BB")
	putStr(t, st, "s1/old/trash/x", "X")
	putStr(t, st, "s1/old/backups/1-manifest.json", "{}")
	putStr(t, st, "s1/older/vault/c.md", "other notebook, prefix sibling")
	putStr(t, st, "s1/other/vault/d.md", "other notebook")
}

func TestMoveCopiesFinishesAndLeavesOthers(t *testing.T) {
	st := NewMem()
	seed(t, st)
	ctx := context.Background()
	m, err := StartMove(ctx, st, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := keysUnder(t, st, "s1/new/"); len(got) != 4 {
		t.Fatalf("copied %v", got)
	}
	if getStr(t, st, "s1/new/vault/dir/b.md") != "BB" {
		t.Fatal("content differs")
	}
	res, err := m.Finish(ctx)
	if err != nil || res != (FinishResult{}) {
		t.Fatalf("finish %+v err=%v", res, err)
	}
	if got := keysUnder(t, st, "s1/old/"); len(got) != 0 {
		t.Fatalf("old objects remain: %v", got)
	}
	if got := keysUnder(t, st, "s1/o"); len(got) != 2 { // older/ and other/ untouched
		t.Fatalf("sibling notebooks touched: %v", got)
	}
}

func TestMoveRefusesForeignObjectsAtTarget(t *testing.T) {
	st := NewMem()
	seed(t, st)
	putStr(t, st, "s1/new/vault/mine.md", "belongs to someone else")
	_, err := StartMove(context.Background(), st, "s1/old/", "s1/new/", 0, false)
	if !errors.Is(err, ErrTargetNotEmpty) {
		t.Fatalf("want ErrTargetNotEmpty, got %v", err)
	}
	if got := keysUnder(t, st, "s1/new/"); len(got) != 1 {
		t.Fatalf("a refused move must write nothing: %v", got)
	}
	if got := keysUnder(t, st, "s1/old/"); len(got) != 4 {
		t.Fatalf("source changed: %v", got)
	}
}

func TestMoveResumesOverOwnPartialCopy(t *testing.T) {
	st := NewMem()
	seed(t, st)
	putStr(t, st, "s1/new/vault/a.md", "stale half") // a killed earlier run
	m, err := StartMove(context.Background(), st, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if getStr(t, st, "s1/new/vault/a.md") != "A" {
		t.Fatal("partial copy was not overwritten")
	}
	if res, err := m.Finish(context.Background()); err != nil || res != (FinishResult{}) {
		t.Fatal(res, err)
	}
}

// failingPut fails the Nth put.
type failingPut struct {
	Store
	n, calls int
}

func (f *failingPut) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	f.calls++
	if f.calls == f.n {
		return ErrUnavailable
	}
	return f.Store.Put(ctx, key, r, size)
}

func TestMoveFailureDropsWhatItWrote(t *testing.T) {
	mem := NewMem()
	seed(t, mem)
	st := &failingPut{Store: mem, n: 3}
	_, err := StartMove(context.Background(), st, "s1/old/", "s1/new/", 0, false)
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("want ErrUnavailable, got %v", err)
	}
	if got := keysUnder(t, mem, "s1/new/"); len(got) != 0 {
		t.Fatalf("copies left behind: %v", got)
	}
	if got := keysUnder(t, mem, "s1/old/"); len(got) != 4 {
		t.Fatalf("source changed: %v", got)
	}
}

func TestMoveAbortRemovesCopies(t *testing.T) {
	st := NewMem()
	seed(t, st)
	m, err := StartMove(context.Background(), st, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Abort(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := keysUnder(t, st, "s1/new/"); len(got) != 0 {
		t.Fatalf("copies left: %v", got)
	}
	if got := keysUnder(t, st, "s1/old/"); len(got) != 4 {
		t.Fatalf("source changed: %v", got)
	}
}

func TestMoveFinishCatchesWritesMadeDuringTheMove(t *testing.T) {
	st := NewMem()
	seed(t, st)
	ctx := context.Background()
	m, err := StartMove(ctx, st, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	putStr(t, st, "s1/old/vault/a.md", "A2")          // changed after the copy
	putStr(t, st, "s1/old/vault/fresh.md", "F")       // created after the copy
	putStr(t, st, "s1/new/vault/dir/b.md", "newer-B") // written under the new name after the rename
	time.Sleep(2 * time.Millisecond)
	if _, err := m.Finish(ctx); err != nil {
		t.Fatal(err)
	}
	if getStr(t, st, "s1/new/vault/a.md") != "A2" || getStr(t, st, "s1/new/vault/fresh.md") != "F" {
		t.Fatal("a write made during the move was lost")
	}
	if getStr(t, st, "s1/new/vault/dir/b.md") != "newer-B" {
		t.Fatal("an object written under the new name was overwritten by an older copy")
	}
	if got := keysUnder(t, st, "s1/old/"); len(got) != 0 {
		t.Fatalf("old remain: %v", got)
	}
}

// failingDelete fails every delete under a prefix.
type failingDelete struct{ Store }

func (f failingDelete) Delete(context.Context, string) error { return ErrUnavailable }

func TestMoveFinishCountsFailedDeletes(t *testing.T) {
	mem := NewMem()
	seed(t, mem)
	m, err := StartMove(context.Background(), mem, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	m.st = failingDelete{mem}
	res, err := m.Finish(context.Background())
	if err != nil || res.DeleteFailed != 4 || res.CopyFailed != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	// a second Finish with a working store removes them: idempotent
	m.st = mem
	if res, err := m.Finish(context.Background()); err != nil || res.DeleteFailed != 0 {
		t.Fatal(res, err)
	}
}

func TestMoveRejectsBadPrefixes(t *testing.T) {
	st := NewMem()
	for _, c := range [][2]string{{"", "a/"}, {"a/", ""}, {"a/", "a/"}, {"a/", "a/b/"}, {"a/b/", "a/"}, {"a", "b/"}} {
		if _, err := StartMove(context.Background(), st, c[0], c[1], 0, false); !errors.Is(err, ErrBadKey) {
			t.Errorf("%q -> %q: want ErrBadKey, got %v", c[0], c[1], err)
		}
	}
}

func TestMoveCanceledContext(t *testing.T) {
	st := NewMem()
	seed(t, st)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := StartMove(ctx, st, "s1/old/", "s1/new/", 0, false); err == nil {
		t.Fatal("canceled context must fail")
	}
	if got := keysUnder(t, st, "s1/new/"); len(got) != 0 {
		t.Fatal(got)
	}
}

func TestMoveRequireEmptyRefusesAnyObjectAtTheTarget(t *testing.T) {
	st := NewMem()
	seed(t, st)
	putStr(t, st, "s1/new/vault/a.md", "an earlier archive with the same relative key")
	_, err := StartMove(context.Background(), st, "s1/old/", "s1/new/", 0, true)
	if !errors.Is(err, ErrTargetNotEmpty) {
		t.Fatalf("want ErrTargetNotEmpty, got %v", err)
	}
	if getStr(t, st, "s1/new/vault/a.md") != "an earlier archive with the same relative key" {
		t.Fatal("an existing object was overwritten")
	}
}

// failingGet fails reads of one key, so the recopy of that original fails.
type failingGet struct {
	Store
	key string
	on  bool
}

func (f *failingGet) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if f.on && key == f.key {
		return nil, ErrUnavailable
	}
	return f.Store.Get(ctx, key)
}

func TestMoveFinishKeepsAnOriginalWhoseRecopyFailed(t *testing.T) {
	mem := NewMem()
	seed(t, mem)
	fg := &failingGet{Store: mem, key: "s1/old/vault/a.md"}
	m, err := StartMove(context.Background(), fg, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := mem.Delete(context.Background(), "s1/new/vault/a.md"); err != nil { // the copy is gone
		t.Fatal(err)
	}
	fg.on = true
	res, err := m.Finish(context.Background())
	if err != nil || res.CopyFailed != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if getStr(t, mem, "s1/old/vault/a.md") != "A" {
		t.Fatal("the only copy was deleted")
	}
	if got := keysUnder(t, mem, "s1/old/"); len(got) != 1 {
		t.Fatalf("the other originals should be gone: %v", got)
	}
}

// failingHead answers every Head with an error that is not "not found".
type failingHead struct{ Store }

func (failingHead) Head(context.Context, string) (Info, error) { return Info{}, ErrUnavailable }

func TestMoveFinishNeverCopiesOverOrDeletesOnAnUnknownHead(t *testing.T) {
	mem := NewMem()
	seed(t, mem)
	m, err := StartMove(context.Background(), mem, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	putStr(t, mem, "s1/new/vault/a.md", "newer, written under the new name")
	m.st = failingHead{mem}
	res, err := m.Finish(context.Background())
	if err != nil || res.CopyFailed != 4 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if getStr(t, mem, "s1/new/vault/a.md") != "newer, written under the new name" {
		t.Fatal("a newer object was overwritten")
	}
	if len(keysUnder(t, mem, "s1/old/")) != 4 {
		t.Fatal("originals deleted although their state at the target is unknown")
	}
}

func TestMoveFinishWithAFailingListing(t *testing.T) {
	mem := NewMem()
	seed(t, mem)
	m, err := StartMove(context.Background(), mem, "s1/old/", "s1/new/", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Finish(ctx); err == nil {
		t.Fatal("a canceled context must fail the listing")
	}
	if len(keysUnder(t, mem, "s1/old/")) != 4 {
		t.Fatal("originals touched")
	}
}

func TestMoveFrom(t *testing.T) {
	m, err := StartMove(context.Background(), NewMem(), "s1/old/", "s1/new/", 0, false)
	if err != nil || m.From() != "s1/old/" {
		t.Fatal(m, err)
	}
}
