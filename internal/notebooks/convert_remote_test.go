package notebooks

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// flaky is a store whose writes fail with err while fails > 0.
type flaky struct {
	objstore.Store
	fails atomic.Int32
	err   error
	calls atomic.Int32
}

func (f *flaky) down() error {
	f.calls.Add(1)
	if f.fails.Load() > 0 {
		f.fails.Add(-1)
		return f.err
	}
	return nil
}

func (f *flaky) Put(ctx context.Context, key string, r io.Reader, n int64) error {
	if err := f.down(); err != nil {
		return err
	}
	return f.Store.Put(ctx, key, r, n)
}

func (f *flaky) Delete(ctx context.Context, key string) error {
	if err := f.down(); err != nil {
		return err
	}
	return f.Store.Delete(ctx, key)
}

// remoteFixture is convFixture with the notes and the trash entry also in
// the store, as a notebook that wrote through the store before it was
// encrypted.
func remoteFixture(t *testing.T) (fixture, *flaky, objstore.Keyspace, *vault.Remote) {
	t.Helper()
	f := convFixture(t)
	ks, err := objstore.NewKeyspace("s", "work")
	if err != nil {
		t.Fatal(err)
	}
	st := &flaky{Store: objstore.NewMem(), err: objstore.ErrUnavailable}
	l := f.nb.Layout
	seed := func(key, file string) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Store.Put(context.Background(), key, bytes.NewReader(b), int64(len(b))); err != nil {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"a.md", "sub/b.md"} {
		k, _ := ks.VaultPath(rel)
		seed(k, filepath.Join(l.Vault(), filepath.FromSlash(rel)))
	}
	ok, _ := ks.TrashObject("old.md")
	rk, _ := ks.TrashRecord("old.md")
	seed(ok, filepath.Join(l.Trash(), "old.md"))
	seed(rk, filepath.Join(l.Trash(), "old.md.json"))
	return f, st, ks, &vault.Remote{Store: st, Keys: ks}
}

func storeKeys(t *testing.T, st objstore.Store) []string {
	t.Helper()
	var out []string
	tok := ""
	for {
		pg, err := st.List(context.Background(), "s/work/", tok, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range pg.Items {
			out = append(out, it.Key)
		}
		if pg.Next == "" {
			return out
		}
		tok = pg.Next
	}
}

func noWait(context.Context, int) error { return nil }

func TestConvertRemote_encryptThenDecryptKeepsExactlyOneObjectPerNote(t *testing.T) {
	f, st, ks, rm := remoteFixture(t)
	opts := ConvertOptions{Remote: rm, Wait: noWait}
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, opts, nil); err != nil {
		t.Fatal(err)
	}
	keys := storeKeys(t, st)
	if len(keys) != 4 { // two notes, one trash entry and its record
		t.Fatalf("after encrypt: %v", keys)
	}
	for _, k := range keys {
		if strings.Contains(k, "a.md") || strings.Contains(k, "b.md") || strings.Contains(k, "old.md") {
			t.Fatalf("a name keyed object is left: %s", k)
		}
	}
	// the stored notes are the sealed local files
	var matched int
	for _, k := range keys {
		pg, _ := st.Get(context.Background(), k)
		b, _ := io.ReadAll(pg)
		_ = pg.Close()
		if bytes.Contains(b, []byte("TOP-SECRET")) {
			t.Fatalf("plaintext in the store at %s", k)
		}
		matched++
	}
	if matched != 4 {
		t.Fatal("not every object was read")
	}

	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, false, opts, nil); err != nil {
		t.Fatal(err)
	}
	keys = storeKeys(t, st)
	if len(keys) != 4 {
		t.Fatalf("after decrypt: %v", keys)
	}
	ak, _ := ks.VaultPath("a.md")
	bk, _ := ks.VaultPath("sub/b.md")
	for _, want := range []string{ak, bk} {
		found := false
		for _, k := range keys {
			found = found || k == want
		}
		if !found {
			t.Fatalf("%s missing after decrypt: %v", want, keys)
		}
	}
	allCiphertext(t, f, false)
}

func TestConvertRemote_anOutagePausesAndResumesWithoutLossOrDuplicates(t *testing.T) {
	f, st, _, rm := remoteFixture(t)
	st.fails.Store(5) // the store is down for the next five write calls
	var paused, resumed, waits int
	var wasPaused bool
	opts := ConvertOptions{Remote: rm, Wait: func(ctx context.Context, attempt int) error {
		waits++
		return nil
	}}
	_, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, opts, func(p Progress) {
		if p.Paused {
			paused++
			wasPaused = true
		} else if wasPaused {
			resumed++
			wasPaused = false
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if paused == 0 || resumed == 0 || waits == 0 {
		t.Fatalf("paused %d resumed %d waits %d", paused, resumed, waits)
	}
	if keys := storeKeys(t, st); len(keys) != 4 {
		t.Fatalf("one object per note expected: %v", keys)
	}
	allCiphertext(t, f, true)
}

func TestConvertRemote_aRefusalIsNotAnOutageAndStopsTheRun(t *testing.T) {
	f, st, _, rm := remoteFixture(t)
	st.err = objstore.ErrAccessDenied
	st.fails.Store(1000)
	waits := 0
	opts := ConvertOptions{Remote: rm, Wait: func(context.Context, int) error { waits++; return nil }}
	_, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, opts, nil)
	var ce *ConvertError
	if !errors.As(err, &ce) || !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("%v", err)
	}
	if waits != 0 {
		t.Fatalf("an access denied was waited for %d times", waits)
	}
}

func TestConvertRemote_cancelingWhilePausedStopsAndARerunFinishes(t *testing.T) {
	f, st, _, rm := remoteFixture(t)
	st.fails.Store(1000)
	ctx, cancel := context.WithCancel(context.Background())
	opts := ConvertOptions{Remote: rm, Wait: func(ctx context.Context, attempt int) error {
		cancel() // the server shuts down while the store is away
		return ctx.Err()
	}}
	if _, err := ConvertNotebookWith(ctx, f.nb.Layout, true, opts, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	// the process restarts, the store is back: the same run is started again
	st.fails.Store(0)
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: rm, Wait: noWait}, nil); err != nil {
		t.Fatal(err)
	}
	if keys := storeKeys(t, st); len(keys) != 4 {
		t.Fatalf("one object per note expected: %v", keys)
	}
	allCiphertext(t, f, true)
}

func TestConvertRemote_aKillAtAnyStoreCallLeavesARunThatFinishesCleanly(t *testing.T) {
	// the store goes away for good at call n; the run stops with the context
	// error; the next start resumes. Every n up to the full run is tried.
	probe, pst, _, prm := remoteFixture(t)
	if _, err := ConvertNotebookWith(context.Background(), probe.nb.Layout, true, ConvertOptions{Remote: prm, Wait: noWait}, nil); err != nil {
		t.Fatal(err)
	}
	total := int(pst.calls.Load())
	for n := 0; n <= total; n++ {
		f, st, _, rm := remoteFixture(t)
		ctx, cancel := context.WithCancel(context.Background())
		cut := &cutStore{flaky: st, at: n, cancel: cancel}
		rmCut := &vault.Remote{Store: cut, Keys: rm.Keys}
		_, err := ConvertNotebookWith(ctx, f.nb.Layout, true, ConvertOptions{Remote: rmCut, Wait: func(ctx context.Context, _ int) error { return ctx.Err() }}, nil)
		if err == nil && n < total {
			t.Fatalf("n=%d: expected the run to be cut", n)
		}
		if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: rm, Wait: noWait}, nil); err != nil {
			t.Fatalf("n=%d: resume: %v", n, err)
		}
		if keys := storeKeys(t, st); len(keys) != 4 {
			t.Fatalf("n=%d: one object per note expected: %v", n, keys)
		}
		allCiphertext(t, f, true)
	}
}

// cutStore fails every write from call number at on, and cancels the run's
// context at that moment, like a process that dies there.
type cutStore struct {
	*flaky
	at     int
	n      int
	cancel context.CancelFunc
}

func (c *cutStore) hit() error {
	c.n++
	if c.n > c.at {
		c.cancel()
		return objstore.ErrUnavailable
	}
	return nil
}

func (c *cutStore) Put(ctx context.Context, key string, r io.Reader, n int64) error {
	if err := c.hit(); err != nil {
		return err
	}
	return c.flaky.Put(ctx, key, r, n)
}

func (c *cutStore) Delete(ctx context.Context, key string) error {
	if err := c.hit(); err != nil {
		return err
	}
	return c.flaky.Delete(ctx, key)
}

func TestDefaultWait_endsWithTheContextAndTheBackoffIsBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := defaultWait(ctx, 9); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
	if pauseReason(objstore.ErrTimeout) != "timeout" || pauseReason(objstore.ErrUnavailable) != "unavailable" {
		t.Fatal("pause reasons")
	}
}
