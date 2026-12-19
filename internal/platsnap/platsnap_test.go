package platsnap

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"

	_ "modernc.org/sqlite"
)

const secretValue = "whsec-very-secret-value"

func testKey(b byte) crypt.Key {
	var k crypt.Key
	for i := range k {
		k[i] = b
	}
	return k
}

// makeDB creates a WAL database holding one secret, left open and unflushed
// the way a live server leaves it.
func makeDB(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS secrets(name TEXT PRIMARY KEY, value TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT OR REPLACE INTO secrets VALUES('hook', ?)`, secretValue); err != nil {
		t.Fatal(err)
	}
	return db
}

func readSecret(t *testing.T, path string) string {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	var v string
	if err := db.QueryRow(`SELECT value FROM secrets WHERE name='hook'`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { c.t = c.t.Add(time.Second); return c.t }

func newOpts(t *testing.T, store objstore.Store, buf *bytes.Buffer) (Options, *clock) {
	t.Helper()
	ks, err := objstore.NewKeyspace("store1", "nb1")
	if err != nil {
		t.Fatal(err)
	}
	clk := &clock{t: time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)}
	var log *slog.Logger
	if buf != nil {
		log = slog.New(slog.NewTextHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}
	return Options{
		Store: store,
		Keys:  ks,
		Key:   testKey(7),
		Keep:  3,
		Now:   clk.now,
		Sleep: func(context.Context, time.Duration) error { return nil },
		Log:   log,
	}, clk
}

func keysOf(t *testing.T, st objstore.Store, o Options) []string {
	t.Helper()
	p, err := st.List(context.Background(), o.Keys.PlatformPrefix(), "", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, i := range p.Items {
		out = append(out, i.Key)
	}
	return out
}

func TestSnapshotUploadsSealedConsistentCopy(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "platform.db")
	makeDB(t, src) // WAL still holds the row: a raw file copy would miss it
	st := objstore.NewMem()
	var logs bytes.Buffer
	o, _ := newOpts(t, st, &logs)

	res, err := Snapshot(context.Background(), o, src)
	if err != nil {
		t.Fatal(err)
	}
	keys := keysOf(t, st, o)
	if len(keys) != 1 || res.Key != keys[0] {
		t.Fatalf("keys = %v, result %+v", keys, res)
	}
	r, err := st.Get(context.Background(), keys[0])
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(r)
	_ = r.Close()
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte(secretValue)) || bytes.Contains(raw, []byte("SQLite format")) {
		t.Fatal("the uploaded snapshot is not ciphertext")
	}
	if strings.Contains(logs.String(), secretValue) {
		t.Fatal("a secret reached the log")
	}
	if !strings.Contains(logs.String(), "platform snapshot") {
		t.Errorf("no snapshot log event: %s", logs.String())
	}
	if leftovers, _ := filepath.Glob(filepath.Join(dir, "*.snap*")); len(leftovers) > 0 {
		t.Errorf("temporary files left: %v", leftovers)
	}
}

func TestSnapshotMissingSourceIsReported(t *testing.T) {
	o, _ := newOpts(t, objstore.NewMem(), nil)
	_, err := Snapshot(context.Background(), o, filepath.Join(t.TempDir(), "none.db"))
	if !errors.Is(err, ErrNoSource) {
		t.Fatalf("err = %v, want ErrNoSource", err)
	}
}

func TestRetentionKeepsNewestAndIsBounded(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	o, _ := newOpts(t, st, nil)
	var last string
	for i := 0; i < 6; i++ {
		res, err := Snapshot(context.Background(), o, src)
		if err != nil {
			t.Fatal(err)
		}
		last = res.Key
	}
	keys := keysOf(t, st, o)
	if len(keys) != 3 || keys[2] != last {
		t.Fatalf("kept %v, want the 3 newest ending at %s", keys, last)
	}
}

func TestRestoreOnFreshDisk(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	o, _ := newOpts(t, st, nil)
	if _, err := Snapshot(context.Background(), o, src); err != nil {
		t.Fatal(err)
	}

	dst := filepath.Join(t.TempDir(), "platform.db")
	res, err := Restore(context.Background(), o, dst)
	if err != nil {
		t.Fatal(err)
	}
	if res.Key == "" {
		t.Error("no key reported")
	}
	if got := readSecret(t, dst); got != secretValue {
		t.Fatalf("restored secret = %q", got)
	}
}

func TestRestoreNeverOverwritesLocalData(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	o, _ := newOpts(t, st, nil)
	if _, err := Snapshot(context.Background(), o, src); err != nil {
		t.Fatal(err)
	}
	local := filepath.Join(t.TempDir(), "platform.db")
	if err := os.WriteFile(local, []byte("newer local data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Restore(context.Background(), o, local); !errors.Is(err, ErrLocalExists) {
		t.Fatalf("err = %v, want ErrLocalExists", err)
	}
	if b, _ := os.ReadFile(local); string(b) != "newer local data" {
		t.Fatal("local file was overwritten")
	}
}

func TestRestoreWithoutSnapshot(t *testing.T) {
	o, _ := newOpts(t, objstore.NewMem(), nil)
	_, err := Restore(context.Background(), o, filepath.Join(t.TempDir(), "platform.db"))
	if !errors.Is(err, ErrNoSnapshot) {
		t.Fatalf("err = %v, want ErrNoSnapshot", err)
	}
}

func TestRestoreSkipsCorruptNewestAndUsesPreviousValid(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	var logs bytes.Buffer
	o, _ := newOpts(t, st, &logs)
	good, err := Snapshot(context.Background(), o, src)
	if err != nil {
		t.Fatal(err)
	}
	// A newer object that is garbage (truncated upload from another tool).
	bad := o.Keys.PlatformPrefix() + "snapshot-29990101T000000.000Z.db"
	if err := st.Put(context.Background(), bad, strings.NewReader("garbage"), 7); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "platform.db")
	res, err := Restore(context.Background(), o, dst)
	if err != nil {
		t.Fatal(err)
	}
	if res.Key != good.Key || res.Skipped != 1 {
		t.Fatalf("result %+v, want key %s and 1 skipped", res, good.Key)
	}
	if readSecret(t, dst) != secretValue {
		t.Fatal("wrong content")
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("a skipped corrupt snapshot is not logged as a warning: %s", logs.String())
	}
}

func TestRestoreWrongKeyIsNoValidSnapshotAndWritesNothing(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	o, _ := newOpts(t, st, nil)
	if _, err := Snapshot(context.Background(), o, src); err != nil {
		t.Fatal(err)
	}
	o.Key = testKey(9)
	var logs bytes.Buffer
	o.Log = slog.New(slog.NewTextHandler(&logs, nil))
	dst := filepath.Join(t.TempDir(), "platform.db")
	if _, err := Restore(context.Background(), o, dst); !errors.Is(err, ErrNoValidSnapshot) {
		t.Fatalf("err = %v, want ErrNoValidSnapshot", err)
	}
	if !strings.Contains(logs.String(), "signing key") {
		t.Errorf("no hint about the key: %s", logs.String())
	}
	if _, err := os.Stat(dst); !os.IsNotExist(err) {
		t.Fatal("a file was written")
	}
}

// flaky fails Put a number of times before it works, or forever.
type flaky struct {
	objstore.Store
	failPuts int32
	puts     atomic.Int32
}

func (f *flaky) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	if f.puts.Add(1) <= f.failPuts {
		return fmt.Errorf("boom: %w", objstore.ErrUnavailable)
	}
	return f.Store.Put(ctx, key, r, size)
}

func TestSnapshotRetriesAndPreviousSnapshotStaysValid(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	mem := objstore.NewMem()
	o, _ := newOpts(t, mem, nil)
	first, err := Snapshot(context.Background(), o, src)
	if err != nil {
		t.Fatal(err)
	}

	// Two failed tries, then success: one retry-able outage.
	fl := &flaky{Store: mem, failPuts: 2}
	var logs bytes.Buffer
	o2, _ := newOpts(t, fl, &logs)
	o2.Now = func() time.Time { return time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC) }
	res, err := Snapshot(context.Background(), o2, src)
	if err != nil {
		t.Fatal(err)
	}
	if res.Retries != 2 {
		t.Errorf("retries = %d, want 2", res.Retries)
	}

	// A permanent outage: the earlier snapshots remain and restore.
	down := &flaky{Store: mem, failPuts: 1 << 30}
	o3, _ := newOpts(t, down, &logs)
	o3.Now = func() time.Time { return time.Date(2026, 3, 3, 0, 0, 0, 0, time.UTC) }
	_, err = Snapshot(context.Background(), o3, src)
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if got := len(keysOf(t, mem, o)); got != 2 {
		t.Fatalf("objects = %d, want 2 (first + retried one)", got)
	}
	if !strings.Contains(logs.String(), "level=WARN") || !strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("retry and failure levels missing: %s", logs.String())
	}
	dst := filepath.Join(t.TempDir(), "platform.db")
	if _, err := Restore(context.Background(), o, dst); err != nil {
		t.Fatal(err)
	}
	_ = first
}

func TestSnapshotAccessDeniedIsNotRetried(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	var calls atomic.Int32
	st := denyPut{Store: objstore.NewMem(), calls: &calls}
	o, _ := newOpts(t, st, nil)
	if _, err := Snapshot(context.Background(), o, src); !errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("err = %v", err)
	}
	if calls.Load() != 1 {
		t.Errorf("put called %d times, want 1", calls.Load())
	}
}

type denyPut struct {
	objstore.Store
	calls *atomic.Int32
}

func (d denyPut) Put(context.Context, string, io.Reader, int64) error {
	d.calls.Add(1)
	return objstore.ErrAccessDenied
}

func TestSnapshotCanceledDuringBackoff(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	o, _ := newOpts(t, &flaky{Store: objstore.NewMem(), failPuts: 1 << 30}, nil)
	o.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if _, err := Snapshot(context.Background(), o, src); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}

func TestDeriveKeySeparatesPurposeAndSecret(t *testing.T) {
	a, err := DeriveKey([]byte(strings.Repeat("a", 32)))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := DeriveKey([]byte(strings.Repeat("a", 32)))
	c, _ := DeriveKey([]byte(strings.Repeat("b", 32)))
	if a != b {
		t.Error("derivation is not deterministic")
	}
	if a == c {
		t.Error("different secrets give the same key")
	}
	if a == (crypt.Key{}) {
		t.Error("zero key")
	}
}

func TestPruneFailureDoesNotFailSnapshot(t *testing.T) {
	src := filepath.Join(t.TempDir(), "platform.db")
	makeDB(t, src)
	mem := objstore.NewMem()
	o, _ := newOpts(t, &noDelete{Store: mem}, nil)
	for i := 0; i < 5; i++ {
		res, err := Snapshot(context.Background(), o, src)
		if err != nil {
			t.Fatal(err)
		}
		if i >= 3 && res.PruneErr == nil {
			t.Error("prune failure not reported on the result")
		}
	}
}

type noDelete struct{ objstore.Store }

func (noDelete) Delete(context.Context, string) error { return objstore.ErrUnavailable }

// A hostile or damaged store must not make a restore fill the disk: a
// snapshot that decrypts to more than the cap is unusable, and nothing is
// left behind.
func TestRestoreRefusesASnapshotLargerThanTheCap(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "platform.db")
	makeDB(t, src)
	st := objstore.NewMem()
	o, _ := newOpts(t, st, nil)
	if _, err := Snapshot(context.Background(), o, src); err != nil {
		t.Fatal(err)
	}
	old := maxRestoreBytes
	maxRestoreBytes = 512
	t.Cleanup(func() { maxRestoreBytes = old })

	dst := filepath.Join(t.TempDir(), "platform.db")
	if _, err := Restore(context.Background(), o, dst); !errors.Is(err, ErrNoValidSnapshot) {
		t.Fatalf("err = %v, want ErrNoValidSnapshot", err)
	}
	if _, err := os.Lstat(dst); err == nil {
		t.Fatal("an oversized snapshot was restored")
	}
	ents, _ := os.ReadDir(filepath.Dir(dst))
	if len(ents) != 0 {
		t.Fatalf("leftovers: %v", ents)
	}
}
