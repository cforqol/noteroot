package backup

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

// fakeRemote is an in-memory object store with injectable failures and a
// record of every call, so a test can say what was written, read and deleted.
type fakeRemote struct {
	*objstore.Mem
	mu      sync.Mutex
	puts    []string
	deletes []string
	// putErr decides the error of the n-th (1-based) put of a key.
	putErr func(key string, n int) error
	putN   map[string]int
	// corruptGet flips a byte of what Get returns, for the first n gets of a key.
	corruptGet map[string]int
	listErr    error
	deleteErr  func(key string) error
}

func newRemote() *fakeRemote {
	return &fakeRemote{Mem: objstore.NewMem(), putN: map[string]int{}, corruptGet: map[string]int{}}
}

func (f *fakeRemote) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	f.mu.Lock()
	f.putN[key]++
	n := f.putN[key]
	f.puts = append(f.puts, key)
	hook := f.putErr
	f.mu.Unlock()
	if hook != nil {
		if err := hook(key, n); err != nil {
			return err
		}
	}
	return f.Mem.Put(ctx, key, r, size)
}

func (f *fakeRemote) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	rc, err := f.Mem.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	flip := f.corruptGet[key] > 0
	if flip {
		f.corruptGet[key]--
	}
	f.mu.Unlock()
	if !flip {
		return rc, nil
	}
	defer func() { _ = rc.Close() }()
	b, _ := io.ReadAll(rc)
	if len(b) > 0 {
		b[0] ^= 0xff
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}

func (f *fakeRemote) Delete(ctx context.Context, key string) error {
	f.mu.Lock()
	f.deletes = append(f.deletes, key)
	hook := f.deleteErr
	f.mu.Unlock()
	if hook != nil {
		if err := hook(key); err != nil {
			return err
		}
	}
	return f.Mem.Delete(ctx, key)
}

func (f *fakeRemote) List(ctx context.Context, prefix, token string, limit int) (objstore.Page, error) {
	if f.listErr != nil {
		return objstore.Page{}, f.listErr
	}
	return f.Mem.List(ctx, prefix, token, limit)
}

func (f *fakeRemote) keys(t *testing.T, prefix string) []string {
	t.Helper()
	var out []string
	token := ""
	for {
		p, err := f.Mem.List(context.Background(), prefix, token, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, it := range p.Items {
			out = append(out, it.Key)
		}
		if p.Next == "" {
			sort.Strings(out)
			return out
		}
		token = p.Next
	}
}

func testKeys(t *testing.T) objstore.Keyspace {
	t.Helper()
	ks, err := objstore.NewKeyspace(strings.Repeat("ab", 16), "work")
	if err != nil {
		t.Fatal(err)
	}
	return ks
}

// localBackup writes a saved backup (two files and a manifest) named by stamp
// into dir and returns its manifest, and the path of the manifest file.
func localBackup(t *testing.T, dir, stamp string) (Manifest, string) {
	t.Helper()
	m := Manifest{CreatedAt: time.Now().UTC(), BundlePath: stamp + "-vault.bundle", StatePath: stamp + "-state.db"}
	for name, body := range map[string]string{m.BundlePath: "bundle-" + stamp, m.StatePath: "state-" + stamp} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if m.BundleSHA, err = sha256File(filepath.Join(dir, m.BundlePath)); err != nil {
		t.Fatal(err)
	}
	if m.StateSHA, err = sha256File(filepath.Join(dir, m.StatePath)); err != nil {
		t.Fatal(err)
	}
	p, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	return m, p
}

type sleeps struct{ got []time.Duration }

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.got = append(s.got, d)
	return nil
}

func offsiteOpts(t *testing.T, r objstore.Store, s *sleeps) OffsiteOptions {
	t.Helper()
	return OffsiteOptions{Store: r, Keys: testKeys(t), Backoff: time.Second, Sleep: s.sleep,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestShipOffsite_uploadsAndVerifiesEveryFileWithTheManifestLast(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil {
		t.Fatal(err)
	}
	prefix := testKeys(t).BackupPrefix()
	want := []string{
		prefix + "20260301T100000Z-manifest.json",
		prefix + "20260301T100000Z-state.db",
		prefix + "20260301T100000Z-vault.bundle",
	}
	if got := r.keys(t, ""); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("remote keys = %v, want %v", got, want)
	}
	if last := r.puts[len(r.puts)-1]; last != prefix+"20260301T100000Z-manifest.json" {
		t.Fatalf("the manifest must be written last: %v", r.puts)
	}
	for _, name := range []string{m.BundlePath, m.StatePath, filepath.Base(mp)} {
		rc, err := r.Mem.Get(context.Background(), prefix+name)
		if err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(rc)
		_ = rc.Close()
		local, _ := os.ReadFile(filepath.Join(dir, name))
		if !bytes.Equal(got, local) {
			t.Errorf("%s: the remote bytes differ from the local file", name)
		}
	}
	if res.Uploaded != 3 || res.Retries != 0 {
		t.Fatalf("result = %+v", res)
	}
}

func TestShipOffsite_aFailedPutIsRetriedWithGrowingBackoff(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.putErr = func(key string, n int) error {
		if strings.HasSuffix(key, "-vault.bundle") && n <= 2 {
			return objstore.ErrUnavailable
		}
		return nil
	}
	sl := &sleeps{}
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, sl), dir, m, mp)
	if err != nil {
		t.Fatal(err)
	}
	if res.Retries != 2 || res.Uploaded != 3 {
		t.Fatalf("result = %+v", res)
	}
	if len(sl.got) != 2 || sl.got[0] != time.Second || sl.got[1] != 2*time.Second {
		t.Fatalf("backoff = %v, want 1s then 2s", sl.got)
	}
}

func TestShipOffsite_givesUpAfterTheAttemptsAndNeverPrunes(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	old := testKeys(t).BackupPrefix() + "20250101T000000Z-manifest.json"
	_ = r.Mem.Put(context.Background(), old, strings.NewReader("x"), 1)
	r.putErr = func(string, int) error { return objstore.ErrUnavailable }
	sl := &sleeps{}
	o := offsiteOpts(t, r, sl)
	o.Attempts = 3
	_, err := ShipOffsite(context.Background(), o, dir, m, mp)
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("err = %v, want ErrUnavailable", err)
	}
	if len(r.puts) != 3 || len(sl.got) != 2 {
		t.Fatalf("puts=%d sleeps=%d, want 3 and 2", len(r.puts), len(sl.got))
	}
	if len(r.deletes) != 0 {
		t.Fatalf("pruned after a failed upload: %v", r.deletes)
	}
}

func TestShipOffsite_doesNotRetryWhatRetryingCannotFix(t *testing.T) {
	for name, cause := range map[string]error{"denied": objstore.ErrAccessDenied, "bad key": objstore.ErrBadKey} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m, mp := localBackup(t, dir, "20260301T100000Z")
			r := newRemote()
			r.putErr = func(string, int) error { return cause }
			sl := &sleeps{}
			_, err := ShipOffsite(context.Background(), offsiteOpts(t, r, sl), dir, m, mp)
			if !errors.Is(err, cause) || len(r.puts) != 1 || len(sl.got) != 0 {
				t.Fatalf("err=%v puts=%d sleeps=%v", err, len(r.puts), sl.got)
			}
		})
	}
}

func TestShipOffsite_stopsWhenTheContextEndsDuringBackoff(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.putErr = func(string, int) error { return objstore.ErrTimeout }
	o := offsiteOpts(t, r, &sleeps{})
	o.Sleep = func(ctx context.Context, d time.Duration) error { return context.Canceled }
	if _, err := ShipOffsite(context.Background(), o, dir, m, mp); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestShipOffsite_aRemoteCopyThatDiffersFromTheManifestIsRetriedThenRefused(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	key := testKeys(t).BackupPrefix() + m.StatePath

	// Corrupt once: the second attempt verifies.
	r := newRemote()
	r.corruptGet[key] = 1
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil || res.Retries != 1 {
		t.Fatalf("one bad read: res=%+v err=%v", res, err)
	}

	// Corrupt every time: refused, and nothing pruned.
	r = newRemote()
	r.corruptGet[key] = 100
	_ = r.Mem.Put(context.Background(), testKeys(t).BackupPrefix()+"20250101T000000Z-manifest.json", strings.NewReader("x"), 1)
	_, err = ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if !errors.Is(err, ErrRemoteMismatch) {
		t.Fatalf("err = %v, want ErrRemoteMismatch", err)
	}
	if len(r.deletes) != 0 {
		t.Fatalf("pruned after an unverified upload: %v", r.deletes)
	}
}

func TestShipOffsite_aMissingRemoteCopyAfterPutIsAMismatch(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.putErr = func(key string, n int) error { return nil }
	// A store that accepts the put and loses the object.
	lossy := &lossyStore{fakeRemote: r}
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, lossy, &sleeps{}), dir, m, mp); !errors.Is(err, ErrRemoteMismatch) {
		t.Fatalf("err = %v, want ErrRemoteMismatch", err)
	}
}

type lossyStore struct{ *fakeRemote }

func (l *lossyStore) Put(ctx context.Context, key string, r io.Reader, size int64) error {
	_, _ = io.Copy(io.Discard, r)
	return nil
}

func TestShipOffsite_refusesAFileThatIsNotPartOfTheBackupNamingScheme(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	m.BundlePath = "../escape.bundle"
	r := newRemote()
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err == nil {
		t.Fatal("a path outside the backup directory must be refused")
	}
	if len(r.puts) != 0 {
		t.Fatalf("something was uploaded: %v", r.puts)
	}
}

func TestShipOffsite_aMissingLocalFileFailsBeforeAnythingIsPruned(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	_ = os.Remove(filepath.Join(dir, m.StatePath))
	r := newRemote()
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err == nil {
		t.Fatal("want an error for a missing local file")
	}
	if len(r.deletes) != 0 {
		t.Fatalf("pruned: %v", r.deletes)
	}
}

// seed puts a complete backup (three objects) under the keyspace at stamp.
func seed(t *testing.T, r *fakeRemote, ks objstore.Keyspace, stamp string) {
	t.Helper()
	for _, suffix := range []string{"-manifest.json", "-vault.bundle", "-state.db"} {
		if err := r.Mem.Put(context.Background(), ks.BackupPrefix()+stamp+suffix, strings.NewReader("x"), 1); err != nil {
			t.Fatal(err)
		}
	}
}

func stampOf(day time.Time, hour int) string {
	return day.Add(time.Duration(hour) * time.Hour).Format("20060102T150405Z")
}

func TestShipOffsite_twelveWeeksOfDailyBackupsLeaveSevenDailyAndFourWeekly(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	// 2026-03-01 is a Sunday. Twelve weeks of days, two backups per day.
	last := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	first := last.AddDate(0, 0, -(12*7 - 1))
	for d := first; d.Before(last); d = d.AddDate(0, 0, 1) {
		seed(t, r, ks, stampOf(d, 1))
		seed(t, r, ks, stampOf(d, 23))
	}
	// Things that are not this store's backups must survive untouched.
	other := []string{
		ks.Prefix() + "vault/ab/some-note",
		ks.Prefix() + "blobs/" + strings.Repeat("c", 64),
		ks.BackupPrefix() + "README.txt",
		strings.Repeat("cd", 16) + "/work/backups/20200101T000000Z-manifest.json",
		strings.Repeat("ab", 16) + "/other/backups/20200101T000000Z-manifest.json",
	}
	for _, k := range other {
		_ = r.Mem.Put(context.Background(), k, strings.NewReader("keep"), 4)
	}

	dir := t.TempDir()
	m, mp := localBackup(t, dir, stampOf(last, 23))
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil || res.PruneErr != nil {
		t.Fatalf("ship: %v / %v", err, res.PruneErr)
	}

	var manifests []string
	for _, k := range r.keys(t, ks.BackupPrefix()) {
		if strings.HasSuffix(k, "-manifest.json") {
			manifests = append(manifests, strings.TrimSuffix(strings.TrimPrefix(k, ks.BackupPrefix()), "-manifest.json"))
		}
	}
	// 7 daily: Feb 23..Mar 1, the newest backup of each day (23:00). 3 more
	// weekly: the newest backup of the weeks starting Feb 16, Feb 9 and
	// Feb 2 (their Sundays at 23:00); the newest of the week starting Feb 23
	// is already a daily, so a backup counts once.
	var want []string
	for d := 0; d < 7; d++ {
		want = append(want, stampOf(time.Date(2026, 2, 23, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d), 23))
	}
	for _, sunday := range []int{22, 15, 8} {
		want = append(want, stampOf(time.Date(2026, 2, sunday, 0, 0, 0, 0, time.UTC), 23))
	}
	sort.Strings(want)
	sort.Strings(manifests)
	if strings.Join(manifests, ",") != strings.Join(want, ",") {
		t.Fatalf("kept %d backups:\n%v\nwant %d:\n%v", len(manifests), manifests, len(want), want)
	}
	// 83 days seeded at two backups each, plus the one shipped: 167 backups,
	// 10 kept, so 157 pruned (a backup counts once, whole).
	if res.Kept != 10 || res.Pruned != 157 {
		t.Fatalf("result = %+v, want 10 kept and 157 pruned", res)
	}
	// Each kept backup is whole (three objects), and nothing else is left.
	var left []string
	for _, k := range r.keys(t, ks.BackupPrefix()) {
		if !strings.HasSuffix(k, "README.txt") {
			left = append(left, k)
		}
	}
	if len(left) != 10*3 {
		t.Fatalf("%d backup objects left, want 30: %v", len(left), left)
	}
	for _, k := range other {
		if _, err := r.Head(context.Background(), k); err != nil {
			t.Errorf("%s was touched: %v", k, err)
		}
	}
}

func TestShipOffsite_aPruneFailureIsReportedNotFatalAndRetriedNextTime(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	for d := 0; d < 12; d++ {
		seed(t, r, ks, stampOf(time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC).AddDate(0, 0, d), 12))
	}
	fail := true
	r.deleteErr = func(string) error {
		if fail {
			return objstore.ErrUnavailable
		}
		return nil
	}
	dir := t.TempDir()
	m, mp := localBackup(t, dir, stampOf(time.Date(2026, 2, 13, 0, 0, 0, 0, time.UTC), 12))
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil {
		t.Fatalf("a prune failure must not fail the upload: %v", err)
	}
	if res.PruneErr == nil || !errors.Is(res.PruneErr, objstore.ErrUnavailable) {
		t.Fatalf("PruneErr = %v", res.PruneErr)
	}
	if _, err := r.Head(context.Background(), ks.BackupPrefix()+filepath.Base(mp)); err != nil {
		t.Fatalf("the verified upload is gone: %v", err)
	}

	// The next successful upload prunes what was left.
	fail = false
	m2, mp2 := localBackup(t, dir, stampOf(time.Date(2026, 2, 14, 0, 0, 0, 0, time.UTC), 12))
	res, err = ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m2, mp2)
	if err != nil || res.PruneErr != nil || res.Pruned == 0 {
		t.Fatalf("second run: %+v %v", res, err)
	}
}

func TestShipOffsite_aListFailureIsAPruneFailure(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.listErr = objstore.ErrTimeout
	res, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp)
	if err != nil || !errors.Is(res.PruneErr, objstore.ErrTimeout) {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestShipOffsite_incompleteOlderBackupsAreLeftoversAndAreRemoved(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	// An older upload that died before its manifest was written.
	_ = r.Mem.Put(context.Background(), ks.BackupPrefix()+"20260101T000000Z-vault.bundle", strings.NewReader("x"), 1)
	// A newer incomplete one is not ours to judge.
	_ = r.Mem.Put(context.Background(), ks.BackupPrefix()+"20260401T000000Z-vault.bundle", strings.NewReader("x"), 1)
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	if _, err := ShipOffsite(context.Background(), offsiteOpts(t, r, &sleeps{}), dir, m, mp); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Head(context.Background(), ks.BackupPrefix()+"20260101T000000Z-vault.bundle"); !errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("an old incomplete upload stayed: %v", err)
	}
	if _, err := r.Head(context.Background(), ks.BackupPrefix()+"20260401T000000Z-vault.bundle"); err != nil {
		t.Errorf("a newer incomplete upload was removed: %v", err)
	}
}

func TestShipOffsite_suffixedStampsOfTheSameSecondOrderByCreation(t *testing.T) {
	ks := testKeys(t)
	r := newRemote()
	// The same second, three backups: the stamp, then -2 and -10.
	for _, s := range []string{"20260301T100000Z", "20260301T100000Z-2", "20260301T100000Z-10"} {
		seed(t, r, ks, s)
	}
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z-11")
	res, err := ShipOffsite(context.Background(), OffsiteOptions{Store: r, Keys: ks, Retention: Retention{Daily: 1, Weekly: 1},
		Sleep: (&sleeps{}).sleep, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}, dir, m, mp)
	if err != nil || res.Kept != 1 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	got := r.keys(t, ks.BackupPrefix())
	for _, k := range got {
		if !strings.Contains(k, "20260301T100000Z-11-") {
			t.Fatalf("only the newest (-11) should remain, got %v", got)
		}
	}
}

func TestShipOffsite_logsLevelsAndNeverTheRemoteErrorText(t *testing.T) {
	dir := t.TempDir()
	m, mp := localBackup(t, dir, "20260301T100000Z")
	r := newRemote()
	r.putErr = func(string, int) error {
		return fmt.Errorf("PUT https://s3.example/b?X-Amz-Signature=SECRETSIG: %w", objstore.ErrUnavailable)
	}
	var buf bytes.Buffer
	o := offsiteOpts(t, r, &sleeps{})
	o.Log = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	o.Attempts = 2
	_, err := ShipOffsite(context.Background(), o, dir, m, mp)
	if err == nil {
		t.Fatal("want an error")
	}
	if strings.Contains(err.Error(), "SECRETSIG") {
		t.Fatalf("the error carries remote text: %v", err)
	}
	out := buf.String()
	if strings.Contains(out, "SECRETSIG") || strings.Contains(out, "s3.example") {
		t.Fatalf("the log carries remote text:\n%s", out)
	}
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "level=ERROR") {
		t.Fatalf("want WARN for the retry and ERROR for giving up:\n%s", out)
	}
}

func TestRetentionDefaults(t *testing.T) {
	if got := (Retention{}).orDefault(); got != DefaultRetention || DefaultRetention.Daily != 7 || DefaultRetention.Weekly != 4 {
		t.Fatalf("defaults = %+v", got)
	}
	if got := (Retention{Daily: 2, Weekly: 1}).orDefault(); got.Daily != 2 || got.Weekly != 1 {
		t.Fatalf("explicit = %+v", got)
	}
}
