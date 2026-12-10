package platsnap

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// failing makes selected operations fail.
type failing struct {
	objstore.Store
	list, get error
	pages     bool // return one item per page
}

func (f failing) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if f.list != nil {
		return objstore.Page{}, f.list
	}
	if f.pages {
		return f.Store.List(ctx, prefix, token, 1)
	}
	return f.Store.List(ctx, prefix, token, limit)
}

func (f failing) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if f.get != nil {
		return nil, f.get
	}
	return f.Store.Get(ctx, key)
}

func seeded(t *testing.T, n int) (*objstore.Mem, Options, string) {
	t.Helper()
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	mem := objstore.NewMem()
	o, _ := newOpts(t, mem, nil)
	o.Keep = 10
	for i := 0; i < n; i++ {
		if _, err := Snapshot(context.Background(), o, src); err != nil {
			t.Fatal(err)
		}
	}
	return mem, o, src
}

func TestRestoreStoreOutageIsNotACorruptSnapshot(t *testing.T) {
	mem, o, _ := seeded(t, 2)
	for _, e := range []error{objstore.ErrUnavailable, objstore.ErrTimeout, objstore.ErrAccessDenied} {
		o.Store = failing{Store: mem, get: e}
		_, err := Restore(context.Background(), o, filepath.Join(t.TempDir(), "platform.db"))
		if !errors.Is(err, e) {
			t.Errorf("get error %v: Restore = %v", e, err)
		}
	}
}

func TestRestoreListFailure(t *testing.T) {
	mem, o, _ := seeded(t, 1)
	o.Store = failing{Store: mem, list: objstore.ErrUnavailable}
	if _, err := Restore(context.Background(), o, filepath.Join(t.TempDir(), "platform.db")); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestSnapshotListFailureOnlyFailsPrune(t *testing.T) {
	mem, o, src := seeded(t, 1)
	o.Store = failing{Store: mem, list: objstore.ErrUnavailable}
	res, err := Snapshot(context.Background(), o, src)
	if err != nil || res.PruneErr == nil {
		t.Fatalf("err = %v, PruneErr = %v", err, res.PruneErr)
	}
}

func TestListingFollowsPages(t *testing.T) {
	mem, o, _ := seeded(t, 4)
	o.Store = failing{Store: mem, pages: true}
	o.Keep = 2
	if _, err := Snapshot(context.Background(), o, filepath.Join(filepath.Dir(o.Keys.PlatformPrefix()), "x")); !errors.Is(err, ErrNoSource) {
		t.Fatalf("err = %v", err)
	}
	keys, err := o.names(context.Background())
	if err != nil || len(keys) != 4 {
		t.Fatalf("names = %v, %v", keys, err)
	}
}

func TestRestoreSkipsObjectThatVanished(t *testing.T) {
	mem, o, _ := seeded(t, 2)
	keys, _ := o.names(context.Background())
	o.Store = vanish{Store: mem, key: keys[1]}
	res, err := Restore(context.Background(), o, filepath.Join(t.TempDir(), "platform.db"))
	if err != nil || res.Skipped != 1 || res.Key != keys[0] {
		t.Fatalf("res %+v, err %v", res, err)
	}
}

type vanish struct {
	objstore.Store
	key string
}

func (v vanish) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if key == v.key {
		return nil, objstore.ErrNotFound
	}
	return v.Store.Get(ctx, key)
}

func TestRestoreCanceled(t *testing.T) {
	mem, o, _ := seeded(t, 1)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Restore(ctx, o, filepath.Join(t.TempDir(), "platform.db")); err == nil {
		t.Fatal("canceled restore succeeded")
	}
	_ = mem
}

func TestRestoreRemovesStaleWAL(t *testing.T) {
	_, o, _ := seeded(t, 1)
	dst := filepath.Join(t.TempDir(), "platform.db")
	for _, s := range []string{"-wal", "-shm"} {
		if err := os.WriteFile(dst+s, []byte("stale"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Restore(context.Background(), o, dst); err != nil {
		t.Fatal(err)
	}
	if readSecret(t, dst) != secretValue {
		t.Fatal("wrong content")
	}
}

func TestDefaultsAndSleep(t *testing.T) {
	o := Options{}.withDefaults()
	if o.Keep != DefaultKeep || o.Attempts != 3 || o.Backoff != 2*time.Second || o.Now == nil || o.Sleep == nil || o.Log == nil {
		t.Fatalf("defaults = %+v", o)
	}
	if err := sleepCtx(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepCtx(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestReasonCodes(t *testing.T) {
	for err, want := range map[error]string{
		ErrNoSource:                 "no_source",
		ErrLocalExists:              "local_exists",
		ErrNoSnapshot:               "no_snapshot",
		ErrNoValidSnapshot:          "no_valid_snapshot",
		errBadSnapshot:              "unusable",
		errVerify:                   "verify_failed",
		objstore.ErrAccessDenied:    "access_denied",
		context.DeadlineExceeded:    "timeout",
		objstore.ErrBadKey:          "bad_key",
		context.Canceled:            "canceled",
		objstore.ErrUnavailable:     "unavailable",
		errors.New("anything else"): "error",
	} {
		if got := Reason(err); got != want {
			t.Errorf("Reason(%v) = %q, want %q", err, got, want)
		}
	}
}

func TestClassifyRead(t *testing.T) {
	if !errors.Is(classifyRead(objstore.ErrTimeout), objstore.ErrTimeout) {
		t.Error("a store failure was turned into a bad snapshot")
	}
	if !errors.Is(classifyRead(io.ErrUnexpectedEOF), errBadSnapshot) {
		t.Error("a truncated read is not a bad snapshot")
	}
}

// A clock that stepped back makes the new snapshot sort first: it must still
// survive the prune.
func TestPruneNeverDeletesTheSnapshotJustWritten(t *testing.T) {
	_, o, src := seeded(t, 3)
	o.Keep = 3
	o.Now = func() time.Time { return time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC) }
	res, err := Snapshot(context.Background(), o, src)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := o.Store.Head(context.Background(), res.Key); err != nil {
		t.Fatalf("the new snapshot was pruned: %v", err)
	}
	if res.Kept != 3 {
		t.Errorf("kept = %d, want 3", res.Kept)
	}
}

func TestCleanStaleRemovesLeftoverTempDirs(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{".platsnap-1", ".platrestore-2"} {
		if err := os.MkdirAll(filepath.Join(dir, n), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, n, "copy.db"), []byte("plain"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(dir, "platform.db")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if n := CleanStale(dir); n != 2 {
		t.Fatalf("removed %d, want 2", n)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("platform.db was removed")
	}
}
