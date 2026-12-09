package notebooks

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/vault"
)

// delFlaky fails the next failDel deletes.
type delFlaky struct {
	*flaky
	failDel int
}

func (d *delFlaky) Delete(ctx context.Context, key string) error {
	if d.failDel > 0 {
		d.failDel--
		return objstore.ErrUnavailable
	}
	return d.flaky.Delete(ctx, key)
}

// listFlaky fails the next failList listings.
type listFlaky struct {
	*flaky
	failList int
}

func (d *listFlaky) List(ctx context.Context, p, t string, n int) (objstore.Page, error) {
	if d.failList > 0 {
		d.failList--
		return objstore.Page{}, objstore.ErrUnavailable
	}
	return d.flaky.List(ctx, p, t, n)
}

func encryptFirst(t *testing.T, f fixture, rm *vault.Remote) {
	t.Helper()
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: rm, Wait: noWait}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestConvertRemote_aDecryptThatLosesTheStoreAtAManifestFlushPausesAndFinishes(t *testing.T) {
	f, st, ks, rm := remoteFixture(t)
	l := f.nb.Layout
	for i := 0; i < 70; i++ {
		rel := fmt.Sprintf("many%02d.md", i)
		b := []byte("body " + rel)
		if err := os.WriteFile(filepath.Join(l.Vault(), rel), b, 0o644); err != nil {
			t.Fatal(err)
		}
		k, _ := ks.VaultPath(rel)
		if err := st.Store.Put(context.Background(), k, bytes.NewReader(b), int64(len(b))); err != nil {
			t.Fatal(err)
		}
	}
	encryptFirst(t, f, rm)
	want := len(storeKeys(t, st))
	ds := &delFlaky{flaky: st, failDel: 1}
	paused := false
	opts := ConvertOptions{Remote: &vault.Remote{Store: ds, Keys: ks}, Wait: noWait}
	if _, err := ConvertNotebookWith(context.Background(), l, false, opts, func(p Progress) { paused = paused || p.Paused }); err != nil {
		t.Fatal(err)
	}
	if !paused {
		t.Fatal("the outage at the flush was not reported as a pause")
	}
	if got := len(storeKeys(t, st)); got != want {
		t.Fatalf("one object per note expected: %d, was %d: %v", got, want, storeKeys(t, st))
	}
	allCiphertext(t, f, false)
}

func TestConvertRemote_anOutageAtTheFinalListingPausesBothWays(t *testing.T) {
	for _, enc := range []bool{true, false} {
		f, st, ks, rm := remoteFixture(t)
		if !enc {
			encryptFirst(t, f, rm)
		}
		ls := &listFlaky{flaky: st, failList: 3}
		opts := ConvertOptions{Remote: &vault.Remote{Store: ls, Keys: ks}, Wait: noWait}
		if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, enc, opts, nil); err != nil {
			t.Fatalf("enc=%v: %v", enc, err)
		}
		if got := storeKeys(t, st); len(got) != 4 {
			t.Fatalf("enc=%v: %v", enc, got)
		}
	}
}

func TestConvertRemote_aKillAtAnyStoreCallOfADecryptLeavesARunThatFinishesCleanly(t *testing.T) {
	probe, pst, _, prm := remoteFixture(t)
	encryptFirst(t, probe, prm)
	pst.calls.Store(0)
	if _, err := ConvertNotebookWith(context.Background(), probe.nb.Layout, false, ConvertOptions{Remote: prm, Wait: noWait}, nil); err != nil {
		t.Fatal(err)
	}
	total := int(pst.calls.Load())
	for n := 0; n <= total; n++ {
		f, st, _, rm := remoteFixture(t)
		encryptFirst(t, f, rm)
		ctx, cancel := context.WithCancel(context.Background())
		cut := &cutStore{flaky: st, at: n, cancel: cancel}
		opts := ConvertOptions{Remote: &vault.Remote{Store: cut, Keys: rm.Keys}, Wait: func(ctx context.Context, _ int) error { return ctx.Err() }}
		_, _ = ConvertNotebookWith(ctx, f.nb.Layout, false, opts, nil)
		// a restart: the in-memory name index and key go, the disk stays
		if err := f.reg.Lock("work"); err != nil {
			t.Fatal(err)
		}
		if err := f.reg.Unlock("work", []byte("correct horse")); err != nil {
			t.Fatal(err)
		}
		if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, false, ConvertOptions{Remote: rm, Wait: noWait}, nil); err != nil {
			t.Fatalf("n=%d resume: %v", n, err)
		}
		if got := storeKeys(t, st); len(got) != 4 {
			t.Fatalf("n=%d: one object per note expected: %v", n, got)
		}
		allCiphertext(t, f, false)
	}
}

func TestConvertRemote_aNoteOnlyTheStoreHoldsIsFetchedBeforeItIsConverted(t *testing.T) {
	f, st, ks, _ := remoteFixture(t)
	cold, _ := ks.VaultPath("cold.md")
	if err := st.Store.Put(context.Background(), cold, strings.NewReader("cold TOP-SECRET"), 15); err != nil {
		t.Fatal(err)
	}
	marked := &vault.Remote{Store: st, Keys: ks,
		VaultMarker: filepath.Join(t.TempDir(), "v.done"), TrashMarker: filepath.Join(t.TempDir(), "t.done")}
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: marked, Wait: noWait}, nil); err != nil {
		t.Fatal(err)
	}
	for _, k := range storeKeys(t, st) {
		if strings.HasSuffix(k, "cold.md") {
			t.Fatalf("the plaintext object of a store only note stayed: %s", k)
		}
		b, _ := st.Get(context.Background(), k)
		raw := new(bytes.Buffer)
		_, _ = raw.ReadFrom(b)
		_ = b.Close()
		if bytes.Contains(raw.Bytes(), []byte("TOP-SECRET")) {
			t.Fatalf("plaintext in %s", k)
		}
	}
	if got := storeKeys(t, st); len(got) != 5 {
		t.Fatalf("three notes, one trash entry and its record expected: %v", got)
	}
}

func TestConvertRemote_aCacheThatCannotBeFilledPausesThenFinishes(t *testing.T) {
	f, st, ks, _ := remoteFixture(t)
	ls := &listFlaky{flaky: st, failList: 2}
	marked := &vault.Remote{Store: ls, Keys: ks,
		VaultMarker: filepath.Join(t.TempDir(), "v.done"), TrashMarker: filepath.Join(t.TempDir(), "t.done")}
	paused := false
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: marked, Wait: noWait}, func(p Progress) { paused = paused || p.Paused }); err != nil {
		t.Fatal(err)
	}
	if !paused {
		t.Fatal("no pause reported")
	}
}

func TestConvertRemote_aStoreThatKeepsTimingOutStopsTheRunWithThatError(t *testing.T) {
	f, st, _, rm := remoteFixture(t)
	st.err = objstore.ErrTimeout
	st.fails.Store(1000)
	waits := 0
	opts := ConvertOptions{Remote: rm, MaxTimeouts: 3, Wait: func(context.Context, int) error { waits++; return nil }}
	_, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, opts, nil)
	var ce *ConvertError
	if !errors.As(err, &ce) || !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("%v", err)
	}
	if waits != 2 {
		t.Fatalf("waited %d times for a ceiling of 3", waits)
	}
}

func TestConvertRemote_pauseAndResumeAreLoggedWithNotebookAndDirectionOnly(t *testing.T) {
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })
	f, st, _, rm := remoteFixture(t)
	st.fails.Store(2)
	opts := ConvertOptions{Remote: rm, Wait: noWait, Notebook: "work"}
	if _, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, opts, nil); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"conversion paused", "conversion resumed", `"notebook":"work"`, `"direction":"encrypt"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("log lacks %q:\n%s", want, out)
		}
	}
	for _, bad := range []string{"a.md", "b.md", "old.md", "TOP-SECRET", "s/work"} {
		if strings.Contains(out, bad) {
			t.Fatalf("log carries %q:\n%s", bad, out)
		}
	}
	buf.Reset()
	ctx, cancel := context.WithCancel(context.Background())
	f2, st2, _, rm2 := remoteFixture(t)
	st2.fails.Store(1000)
	opts = ConvertOptions{Remote: rm2, Notebook: "work", Wait: func(ctx context.Context, _ int) error { cancel(); return ctx.Err() }}
	if _, err := ConvertNotebookWith(ctx, f2.nb.Layout, true, opts, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "conversion stopped while paused") {
		t.Fatalf("stop not logged:\n%s", buf.String())
	}
}

func TestConvertRemote_aRefusedCacheFillStopsTheRunBeforeAnythingIsConverted(t *testing.T) {
	f, st, ks, _ := remoteFixture(t)
	st.err = objstore.ErrAccessDenied
	st.fails.Store(0)
	deny := &denyList{flaky: st}
	marked := &vault.Remote{Store: deny, Keys: ks,
		VaultMarker: filepath.Join(t.TempDir(), "v.done"), TrashMarker: filepath.Join(t.TempDir(), "t.done")}
	_, err := ConvertNotebookWith(context.Background(), f.nb.Layout, true, ConvertOptions{Remote: marked, Wait: noWait}, nil)
	var ce *ConvertError
	if !errors.As(err, &ce) || ce.Path != "storage cache" || !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("%v", err)
	}
	if b, err := os.ReadFile(filepath.Join(f.nb.Layout.Vault(), "a.md")); err != nil || !bytes.Contains(b, []byte("TOP-SECRET")) {
		t.Fatalf("a note was converted before the cache was filled: %v", err)
	}
}

// denyList refuses every listing.
type denyList struct{ *flaky }

func (d *denyList) List(context.Context, string, string, int) (objstore.Page, error) {
	return objstore.Page{}, objstore.ErrAccessDenied
}

func TestConvertRemote_aCancelDuringTheCacheFillReturnsTheContextError(t *testing.T) {
	f, st, ks, _ := remoteFixture(t)
	ls := &listFlaky{flaky: st, failList: 5}
	marked := &vault.Remote{Store: ls, Keys: ks, VaultMarker: filepath.Join(t.TempDir(), "v.done")}
	ctx, cancel := context.WithCancel(context.Background())
	opts := ConvertOptions{Remote: marked, Wait: func(ctx context.Context, _ int) error { cancel(); return ctx.Err() }}
	if _, err := ConvertNotebookWith(ctx, f.nb.Layout, true, opts, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("%v", err)
	}
}
