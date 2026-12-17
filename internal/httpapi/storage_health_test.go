package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/objstore"
)

// flaky is a store that fails on demand and counts the calls that reach it.
type flaky struct {
	objstore.Store
	down  atomic.Bool
	calls atomic.Int64
}

func (f *flaky) fail() error {
	f.calls.Add(1)
	if f.down.Load() {
		return objstore.ErrUnavailable
	}
	return nil
}

func (f *flaky) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	if err := f.fail(); err != nil {
		return err
	}
	return f.Store.Put(ctx, k, r, n)
}
func (f *flaky) Get(ctx context.Context, k string) (io.ReadCloser, error) {
	if err := f.fail(); err != nil {
		return nil, err
	}
	return f.Store.Get(ctx, k)
}
func (f *flaky) Head(ctx context.Context, k string) (objstore.Info, error) {
	if err := f.fail(); err != nil {
		return objstore.Info{}, err
	}
	return f.Store.Head(ctx, k)
}
func (f *flaky) Delete(ctx context.Context, k string) error {
	if err := f.fail(); err != nil {
		return err
	}
	return f.Store.Delete(ctx, k)
}
func (f *flaky) List(ctx context.Context, p, t string, l int) (objstore.Page, error) {
	if err := f.fail(); err != nil {
		return objstore.Page{}, err
	}
	return f.Store.List(ctx, p, t, l)
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// readOnlyServer is an opted-in server whose notes store is a flaky wrapper
// over the fake S3, with a clock the test drives.
func readOnlyServer(t *testing.T) (*Server, *flaky, *testClock, *bytes.Buffer) {
	t.Helper()
	srv, f, logs, _ := optInServer(t)
	st, id, err := srv.remoteStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = f
	fl := &flaky{Store: st}
	clk := &testClock{t: time.Unix(1_700_000_000, 0)}
	srv.storeHealth = objstore.NewHealth(objstore.HealthConfig{FailAfter: 3, RecoverAfter: 2, BackoffBase: 5 * time.Second, BackoffMax: time.Minute},
		clk.now, srv.onStorageHealthChange)
	srv.notesRemote.store = objstore.WithHealth(fl, srv.storeHealth)
	srv.notesRemote.id = id
	return srv, fl, clk, logs
}

func statusBody(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	rr := httpDo(t, srv, http.MethodGet, "/api/v1/storage/status", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status route = %d %s", rr.Code, rr.Body)
	}
	var out map[string]map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out["notes"]
}

func TestReadOnly_afterRepeatedStoreFailuresWritesFailFastAndReadsKeepWorking(t *testing.T) {
	srv, fl, _, _ := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 3; i++ {
		if rr := putNoteReq(t, srv, "n.md", "# n"); rr.Code != http.StatusServiceUnavailable {
			t.Fatalf("write %d = %d %s, want 503 while the store fails", i, rr.Code, rr.Body)
		}
	}
	before := fl.calls.Load()
	rr := putNoteReq(t, srv, "n.md", "# n")
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), `"code":"storage_read_only"`) {
		t.Fatalf("read-only write = %d %s, want 423 storage_read_only", rr.Code, rr.Body)
	}
	if fl.calls.Load() != before {
		t.Fatal("a read-only write must fail fast, without a store call")
	}
	// The cache keeps serving the note stored before the outage.
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/note?path=gone.md", "", nil); rr.Code != http.StatusOK {
		t.Fatalf("read while read-only = %d %s", rr.Code, rr.Body)
	}
	st := statusBody(t, srv)
	if st["enabled"] != true || st["readOnly"] != true {
		t.Fatalf("status = %v", st)
	}
}

func TestReadOnly_everyMutatingNoteRouteIsGated(t *testing.T) {
	srv, fl, _, _ := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 3; i++ {
		putNoteReq(t, srv, "n.md", "# n")
	}
	before := fl.calls.Load()
	for _, c := range []struct{ method, url, body string }{
		{http.MethodPut, "/n/work/note?path=x.md", "# x"},
		{http.MethodPatch, "/n/work/note", `{"from":"gone.md","to":"moved.md"}`},
		{http.MethodDelete, "/n/work/note?path=gone.md", ""},
		{http.MethodDelete, "/n/work/trash?name=x", ""},
		{http.MethodPost, "/n/work/trash/purge?all=1", ""},
	} {
		hdr := map[string]string{"Content-Type": "application/json", "Origin": "http://example.com", "If-Match": `"x"`}
		rr := httpDo(t, srv, c.method, c.url, c.body, hdr)
		if rr.Code != http.StatusLocked {
			t.Errorf("%s %s = %d %s, want 423", c.method, c.url, rr.Code, rr.Body)
		}
	}
	if fl.calls.Load() != before {
		t.Fatal("gated routes reached the store")
	}
}

func TestReadOnly_recoversAfterConsecutiveProbeSuccessesWithoutARestart(t *testing.T) {
	srv, fl, clk, logs := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 3; i++ {
		putNoteReq(t, srv, "n.md", "# n")
	}
	ctx := context.Background()

	srv.probeStorage(ctx) // not due yet: no call
	calls := fl.calls.Load()
	srv.probeStorage(ctx)
	if fl.calls.Load() != calls {
		t.Fatal("a probe ran before its backoff elapsed")
	}

	clk.advance(6 * time.Second)
	srv.probeStorage(ctx) // still down: fails, backs off
	if ro, _ := srv.storeHealth.ReadOnly(); !ro {
		t.Fatal("a failed probe must keep it read-only")
	}

	fl.down.Store(false)
	clk.advance(time.Minute)
	srv.probeStorage(ctx)
	if ro, _ := srv.storeHealth.ReadOnly(); !ro {
		t.Fatal("one successful probe is not enough")
	}
	clk.advance(6 * time.Second)
	srv.probeStorage(ctx)
	if ro, _ := srv.storeHealth.ReadOnly(); ro {
		t.Fatal("two successful probes must recover")
	}

	if rr := putNoteReq(t, srv, "after.md", "# after"); rr.Code >= 300 {
		t.Fatalf("write after recovery = %d %s", rr.Code, rr.Body)
	}
	if statusBody(t, srv)["readOnly"] != false {
		t.Fatal("the status must clear")
	}
	out := logs.String()
	if !strings.Contains(out, "note storage is read-only") || !strings.Contains(out, "note storage is writable again") {
		t.Fatalf("missing transition log lines:\n%s", out)
	}
}

func TestReadOnly_logsAreRedactedAndKeepTheRequestId(t *testing.T) {
	srv, fl, _, logs := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 4; i++ {
		putNoteReq(t, srv, "n.md", "# n")
	}
	out := logs.String()
	if strings.Contains(out, srv.cfg.S3Endpoint) || strings.Contains(out, srv.cfg.S3SecretKey) || strings.Contains(out, srv.cfg.S3AccessKey) {
		t.Fatalf("a log line carries the endpoint or a credential:\n%s", out)
	}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if strings.Contains(line, "vault operation failed") && !strings.Contains(line, "request_id=") {
			t.Fatalf("a failure line lacks the request id: %s", line)
		}
	}
	if !strings.Contains(out, "level=ERROR") {
		t.Fatalf("a failed write must log at ERROR:\n%s", out)
	}
}

func TestStorageStatus_notConfiguredIsNeverProbedOrGated(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	st := statusBody(t, srv)
	if st["enabled"] != false || st["readOnly"] != false {
		t.Fatalf("status = %v", st)
	}
	srv.probeStorage(context.Background()) // must not panic or call anything
	if rr := httpDo(t, srv, http.MethodGet, "/api/v1/storage/status", "", nil); rr.Code != http.StatusOK {
		t.Fatal(rr.Code)
	}
}

func TestStorageStatus_requiresCredentials(t *testing.T) {
	srv := newTestServer(t, config.AuthForward, openTestRegistry(t, "work"))
	if rr := httpDo(t, srv, http.MethodGet, "/api/v1/storage/status", "", nil); rr.Code != http.StatusUnauthorized {
		t.Fatalf("no credentials = %d", rr.Code)
	}
}

func TestReadOnly_aNotebookRenameIsRefusedBeforeAnyStoreCall(t *testing.T) {
	srv, fl, _, _ := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 3; i++ {
		putNoteReq(t, srv, "n.md", "# n")
	}
	before := fl.calls.Load()
	hdr := map[string]string{"Content-Type": "application/json", "Origin": "http://example.com"}
	rr := httpDo(t, srv, http.MethodPatch, "/api/v1/notebooks/work", `{"slug":"renamed"}`, hdr)
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), "storage_read_only") {
		t.Fatalf("rename = %d %s, want 423 storage_read_only", rr.Code, rr.Body)
	}
	if fl.calls.Load() != before {
		t.Fatal("the refused rename reached the store")
	}
}

func TestStorageProbeLoop_probesWhileReadOnlyAndStopsWithTheContext(t *testing.T) {
	old := storageProbeEvery
	storageProbeEvery = 2 * time.Millisecond
	defer func() { storageProbeEvery = old }()

	srv, fl, clk, _ := readOnlyServer(t)
	fl.down.Store(true)
	for i := 0; i < 3; i++ {
		putNoteReq(t, srv, "n.md", "# n")
	}
	fl.down.Store(false)
	clk.advance(time.Hour) // every backoff has elapsed

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { srv.storageProbeLoop(ctx); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if ro, _ := srv.storeHealth.ReadOnly(); !ro {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the probe loop never recovered the store")
		}
		clk.advance(time.Minute)
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the probe loop did not stop")
	}
}

func TestProbeStorage_aStoreThatCannotBeOpenedCountsAsAFailure(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	srv.cfg.S3Endpoint = "://bad endpoint"
	for i := 0; i < 3; i++ {
		putNoteReq(t, srv, "a.md", "# a")
	}
	if ro, _ := srv.storeHealth.ReadOnly(); !ro {
		t.Fatal("three failed opens must put the notes read-only")
	}
	srv.probeStorage(context.Background()) // not due: must not panic or open anything
}

func TestRemoteStore_theFirstCallAfterTheStartCheckReportsToo(t *testing.T) {
	srv, f, _, _ := optInServer(t)
	srv.notesRemote.store = nil // as at start: the next call resolves the store
	srv.storeHealth = objstore.NewHealth(objstore.HealthConfig{FailAfter: 3}, nil, nil)
	st, _, err := srv.remoteStore(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	for i := 0; i < 3; i++ {
		_, _ = st.Head(context.Background(), "k")
	}
	if ro, _ := srv.storeHealth.ReadOnly(); !ro {
		t.Fatal("the store returned by the resolving call did not report its failures")
	}
}

func TestVaultError_onlyTheStoreFailingIsAnErrorForAWrite(t *testing.T) {
	for _, c := range []struct {
		name  string
		err   error
		level string
	}{
		{"unavailable", objstore.ErrUnavailable, "ERROR"},
		{"timeout", objstore.ErrTimeout, "ERROR"},
		{"denied", objstore.ErrAccessDenied, "ERROR"},
		{"canceled", context.Canceled, "WARN"},
		{"bad key", objstore.ErrBadKey, "WARN"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := newTestServer(t, config.AuthNone, nil)
			buf := captureServerLog(srv)
			rec := httpDoRecorder()
			srv.vaultError(rec, newPutRequest(), c.err)
			if line := lastLine(buf); line["level"] != c.level {
				t.Errorf("level = %v, want %s", line["level"], c.level)
			}
		})
	}
}

func TestVaultError_aRefusedReadOnlyWriteIsNotAWarningPerRequest(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	rec := httpDoRecorder()
	srv.vaultError(rec, newPutRequest(), errStorageReadOnly)
	if rec.Code != http.StatusLocked {
		t.Fatalf("status = %d", rec.Code)
	}
	if strings.Contains(string(lockedBytes(buf)), `"level":"WARN"`) || strings.Contains(string(lockedBytes(buf)), `"level":"ERROR"`) {
		t.Fatalf("a refused write must not warn on every request: %s", string(lockedBytes(buf)))
	}
}

func TestNew_theHealthSwitchTakesItsSettingsFromTheConfig(t *testing.T) {
	cfg := config.Config{DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "info", AuthMode: config.AuthNone,
		S3FailAfter: 2, S3RecoverAfter: 1, S3ProbeSeconds: 7}
	reg := openTestRegistry(t, "work")
	srv := New(cfg, newTestLogger(), reg)
	stopBackgroundOnCleanup(t, srv)
	srv.storeHealth.Report(objstore.ErrUnavailable)
	if ro, _ := srv.storeHealth.ReadOnly(); ro {
		t.Fatal("one failure must not flip with FailAfter 2")
	}
	srv.storeHealth.Report(objstore.ErrUnavailable)
	ro, since := srv.storeHealth.ReadOnly()
	if !ro {
		t.Fatal("two failures must flip with FailAfter 2")
	}
	if got := srv.storeHealth.NextProbe().Sub(since); got < 6*time.Second || got > 8*time.Second {
		t.Fatalf("first probe in %v, want about 7s", got)
	}
	srv.storeHealth.Report(nil)
	if ro, _ := srv.storeHealth.ReadOnly(); ro {
		t.Fatal("one success must recover with RecoverAfter 1")
	}
}

func httpDoRecorder() *httptest.ResponseRecorder { return httptest.NewRecorder() }

func newPutRequest() *http.Request {
	return httptest.NewRequest(http.MethodPut, "/n/work/note?path=a.md", nil)
}
