package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

// flaky wraps a Store and fails selected operations with err.
type flaky struct {
	objstore.Store
	err     error
	failPut bool
	failGet bool
	failDel bool
	failLst bool
	failHd  bool
	puts    int
	gets    int
	block   chan struct{}
}

func (f *flaky) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	f.puts++
	if f.block != nil {
		select {
		case <-f.block:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if f.failPut {
		return f.err
	}
	return f.Store.Put(ctx, k, r, n)
}

func (f *flaky) Get(ctx context.Context, k string) (io.ReadCloser, error) {
	f.gets++
	if f.failGet {
		return nil, f.err
	}
	return f.Store.Get(ctx, k)
}

func (f *flaky) Head(ctx context.Context, k string) (objstore.Info, error) {
	if f.failHd {
		return objstore.Info{}, f.err
	}
	return f.Store.Head(ctx, k)
}

func (f *flaky) Delete(ctx context.Context, k string) error {
	if f.failDel {
		return f.err
	}
	return f.Store.Delete(ctx, k)
}

func (f *flaky) List(ctx context.Context, p, t string, l int) (objstore.Page, error) {
	if f.failLst {
		return objstore.Page{}, f.err
	}
	return f.Store.List(ctx, p, t, l)
}

func wtPut(t *testing.T, s objstore.Store, key, body string) error {
	t.Helper()
	return s.Put(context.Background(), key, strings.NewReader(body), int64(len(body)))
}

func wtGet(t *testing.T, s objstore.Store, key string) (string, error) {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	if err != nil {
		return "", err
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	return string(b), err
}

func newWT(t *testing.T, remote objstore.Store, opts objstore.WriteThroughOptions) (objstore.Store, objstore.Store) {
	t.Helper()
	cache := objstore.NewMem()
	return objstore.NewWriteThrough(remote, cache, opts), cache
}

const k1 = "s/nb/vault/ab/abcd"

func TestWriteThroughPassesContract(t *testing.T) {
	objstoretest.Contract(t, func(t *testing.T) objstore.Store {
		s, _ := newWT(t, objstore.NewMem(), objstore.WriteThroughOptions{})
		return s
	})
}

func TestWriteThroughPutStoresRemoteThenCache(t *testing.T) {
	remote := objstore.NewMem()
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
	if err := wtPut(t, wt, k1, "hello"); err != nil {
		t.Fatal(err)
	}
	if got, _ := wtGet(t, remote, k1); got != "hello" {
		t.Fatalf("remote: %q", got)
	}
	if got, _ := wtGet(t, cache, k1); got != "hello" {
		t.Fatalf("cache: %q", got)
	}
}

func TestWriteThroughRemoteFailureLeavesCacheUntouched(t *testing.T) {
	for name, cause := range map[string]error{
		"unavailable": objstore.ErrUnavailable,
		"timeout":     objstore.ErrTimeout,
		"denied":      objstore.ErrAccessDenied,
	} {
		t.Run(name, func(t *testing.T) {
			remote := &flaky{Store: objstore.NewMem(), err: cause, failPut: true}
			wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
			err := wtPut(t, wt, k1, "new")
			if !errors.Is(err, cause) {
				t.Fatalf("want %v, got %v", cause, err)
			}
			if _, gerr := wtGet(t, cache, k1); !errors.Is(gerr, objstore.ErrNotFound) {
				t.Fatalf("cache is ahead of S3: %v", gerr)
			}
		})
	}
}

func TestWriteThroughFailedOverwriteKeepsOldContentAndNeverNew(t *testing.T) {
	mem := objstore.NewMem()
	remote := &flaky{Store: mem, err: objstore.ErrUnavailable}
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
	if err := wtPut(t, wt, k1, "old"); err != nil {
		t.Fatal(err)
	}
	remote.failPut = true
	if err := wtPut(t, wt, k1, "new"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatal(err)
	}
	if got, _ := wtGet(t, cache, k1); got != "old" {
		t.Fatalf("cache %q", got)
	}
}

func TestWriteThroughUntypedRemoteErrorBecomesUnavailable(t *testing.T) {
	remote := &flaky{Store: objstore.NewMem(), err: errors.New("dial tcp 10.0.0.1: https://h/b?X-Amz-Signature=SECRET"), failPut: true}
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	err := wtPut(t, wt, k1, "x")
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "X-Amz") {
		t.Fatalf("error leaks remote text: %v", err)
	}
}

func TestWriteThroughDeadlineBecomesTimeout(t *testing.T) {
	remote := &flaky{Store: objstore.NewMem(), block: make(chan struct{})}
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{Timeout: 20 * time.Millisecond})
	start := time.Now()
	err := wtPut(t, wt, k1, "x")
	if !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("got %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("did not fail fast")
	}
	if _, gerr := wtGet(t, cache, k1); !errors.Is(gerr, objstore.ErrNotFound) {
		t.Fatalf("cache ahead: %v", gerr)
	}
}

func TestWriteThroughCallerCancelIsNotRewritten(t *testing.T) {
	remote := &flaky{Store: objstore.NewMem(), block: make(chan struct{})}
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := wt.Put(ctx, k1, strings.NewReader("x"), 1)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestWriteThroughBadSizeLeavesNothing(t *testing.T) {
	remote := objstore.NewMem()
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
	if err := wt.Put(context.Background(), k1, strings.NewReader("abc"), 5); err == nil {
		t.Fatal("size mismatch accepted")
	}
	for _, s := range []objstore.Store{remote, cache} {
		if _, err := s.Head(context.Background(), k1); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("object left behind: %v", err)
		}
	}
}

func TestWriteThroughCacheWriteFailureStillSucceedsAndDropsStaleCopy(t *testing.T) {
	remote := objstore.NewMem()
	mem := objstore.NewMem()
	cache := &flaky{Store: mem, err: errors.New("disk full"), failPut: true}
	wt := objstore.NewWriteThrough(remote, cache, objstore.WriteThroughOptions{})
	if err := mem.Put(context.Background(), k1, strings.NewReader("old"), 3); err != nil {
		t.Fatal(err)
	}
	if err := wtPut(t, wt, k1, "new"); err != nil {
		t.Fatalf("S3 accepted, so the write must succeed: %v", err)
	}
	if got, err := wtGet(t, wt, k1); err != nil || got != "new" {
		t.Fatalf("stale cache served: %q %v", got, err)
	}
}

func TestWriteThroughGetHitsCacheWithoutRemote(t *testing.T) {
	remote := &flaky{Store: objstore.NewMem(), err: objstore.ErrUnavailable}
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	if err := wtPut(t, wt, k1, "v"); err != nil {
		t.Fatal(err)
	}
	remote.failGet, remote.failHd = true, true
	if got, err := wtGet(t, wt, k1); err != nil || got != "v" {
		t.Fatalf("reads must survive S3 failure: %q %v", got, err)
	}
	if info, err := wt.Head(context.Background(), k1); err != nil || info.Size != 1 {
		t.Fatalf("head: %+v %v", info, err)
	}
	if remote.gets != 0 {
		t.Fatalf("remote read %d times", remote.gets)
	}
}

func TestWriteThroughColdReadFillsCache(t *testing.T) {
	remote := objstore.NewMem()
	_ = wtPut(t, remote, k1, "cold")
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
	if got, err := wtGet(t, wt, k1); err != nil || got != "cold" {
		t.Fatalf("%q %v", got, err)
	}
	if got, _ := wtGet(t, cache, k1); got != "cold" {
		t.Fatalf("cache not filled: %q", got)
	}
}

func TestWriteThroughColdHeadAndMissing(t *testing.T) {
	remote := objstore.NewMem()
	_ = wtPut(t, remote, k1, "cold")
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	if info, err := wt.Head(context.Background(), k1); err != nil || info.Size != 4 {
		t.Fatalf("%+v %v", info, err)
	}
	if _, err := wtGet(t, wt, "s/nb/vault/zz/none"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := wt.Head(context.Background(), "s/nb/vault/zz/none"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("%v", err)
	}
}

func TestWriteThroughColdReadRemoteFailureIsTyped(t *testing.T) {
	remote := &flaky{Store: objstore.NewMem(), err: errors.New("boom"), failGet: true, failHd: true}
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	if _, err := wtGet(t, wt, k1); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	if _, err := wt.Head(context.Background(), k1); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

func TestWriteThroughDeleteRemoteFirst(t *testing.T) {
	mem := objstore.NewMem()
	remote := &flaky{Store: mem, err: objstore.ErrUnavailable}
	wt, cache := newWT(t, remote, objstore.WriteThroughOptions{})
	_ = wtPut(t, wt, k1, "v")
	remote.failDel = true
	if err := wt.Delete(context.Background(), k1); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatal(err)
	}
	if got, _ := wtGet(t, cache, k1); got != "v" {
		t.Fatalf("cache dropped before S3 deleted: %q", got)
	}
	remote.failDel = false
	if err := wt.Delete(context.Background(), k1); err != nil {
		t.Fatal(err)
	}
	for _, s := range []objstore.Store{mem, cache} {
		if _, err := s.Head(context.Background(), k1); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("still there: %v", err)
		}
	}
}

func TestWriteThroughListComesFromRemote(t *testing.T) {
	remote := objstore.NewMem()
	_ = wtPut(t, remote, k1, "a")
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	pg, err := wt.List(context.Background(), "s/nb/vault/", "", 0)
	if err != nil || len(pg.Items) != 1 {
		t.Fatalf("%+v %v", pg, err)
	}
	remote2 := &flaky{Store: remote, err: context.DeadlineExceeded, failLst: true}
	wt2, _ := newWT(t, remote2, objstore.WriteThroughOptions{})
	if _, err := wt2.List(context.Background(), "s/nb/", "", 0); !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("%v", err)
	}
}

func TestWriteThroughAgainstFakeS3Injection(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	t.Cleanup(f.Close)
	wt, cache := newWT(t, newS3(t, f), objstore.WriteThroughOptions{})
	if err := wtPut(t, wt, k1, "one"); err != nil {
		t.Fatal(err)
	}
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	if err := wtPut(t, wt, k1, "two"); !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("%v", err)
	}
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusForbidden
		}
		return 0
	}
	if err := wtPut(t, wt, k1, "two"); !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("%v", err)
	}
	f.Inject = nil
	if got, _ := wtGet(t, cache, k1); got != "one" {
		t.Fatalf("cache %q", got)
	}
	if got, _ := wtGet(t, newS3(t, f), k1); got != "one" {
		t.Fatalf("S3 %q", got)
	}
}

func TestWriteThroughLogsFailuresWithoutSecrets(t *testing.T) {
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	defer slog.SetDefault(old)

	remote := &flaky{Store: objstore.NewMem(), err: errors.New("https://h/b?X-Amz-Signature=SECRET"), failPut: true}
	wt, _ := newWT(t, remote, objstore.WriteThroughOptions{})
	_ = wtPut(t, wt, k1, "x")
	out := buf.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "objstore write-through put failed") {
		t.Fatalf("missing warn: %s", out)
	}
	if !strings.Contains(out, "reason=unavailable") {
		t.Fatalf("missing reason: %s", out)
	}
	if strings.Contains(out, "SECRET") || strings.Contains(out, "X-Amz") {
		t.Fatalf("log leaks: %s", out)
	}
	buf.Reset()
	remote.failPut = false
	_ = wtPut(t, wt, k1, "x")
	if !strings.Contains(buf.String(), "level=DEBUG") {
		t.Fatalf("missing debug: %s", buf.String())
	}
}

func TestNewDurableWithoutRemoteIsTheLocalStore(t *testing.T) {
	local := objstore.NewMem()
	if got := objstore.NewDurable(nil, local, objstore.WriteThroughOptions{}); got != objstore.Store(local) {
		t.Fatal("S3 unset must return the local store unchanged")
	}
	if _, ok := objstore.NewDurable(objstore.NewMem(), local, objstore.WriteThroughOptions{}).(*objstore.WriteThrough); !ok {
		t.Fatal("S3 set must return the write-through layer")
	}
}

func TestKeyspaceVaultTrashDraftsPrefixes(t *testing.T) {
	a, _ := objstore.NewKeyspace("s", "nb")
	b, _ := objstore.NewKeyspace("s", "nb2")
	for _, k := range []string{a.Vault("ab", "abcd"), a.Trash("t1"), a.Draft("d1")} {
		if err := a.Owns(k); err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		if err := b.Owns(k); !errors.Is(err, objstore.ErrBadKey) {
			t.Fatalf("%s must be foreign to nb2: %v", k, err)
		}
	}
	if a.Draft("d1") != "s/nb/drafts/d1" || a.VaultPrefix() != "s/nb/vault/" ||
		a.TrashPrefix() != "s/nb/trash/" || a.DraftPrefix() != "s/nb/drafts/" {
		t.Fatalf("scheme: %s %s %s %s", a.Draft("d1"), a.VaultPrefix(), a.TrashPrefix(), a.DraftPrefix())
	}
	st := objstore.Scoped(objstore.NewMem(), a)
	if err := st.Put(context.Background(), b.Draft("d1"), strings.NewReader("x"), 1); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("scoped must refuse nb2: %v", err)
	}
}
