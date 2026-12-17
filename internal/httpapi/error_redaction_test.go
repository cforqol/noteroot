package httpapi

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/vault"
)

// captureServerLog swaps srv's logger for one writing JSON lines into
// the returned buffer.
func captureServerLog(srv *Server) *bytes.Buffer {
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewJSONHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return &buf
}

// assertNoLeak fails when the client-visible text carries any of the
// server-side details.
func assertNoLeak(t *testing.T, what, text string, secrets ...string) {
	t.Helper()
	for _, s := range secrets {
		if s != "" && strings.Contains(text, s) {
			t.Errorf("%s leaks %q: %s", what, s, text)
		}
	}
}

func assertLogged(t *testing.T, buf *bytes.Buffer, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(string(lockedBytes(buf)), w) {
			t.Errorf("log missing %q: %s", w, lockedBytes(buf))
		}
	}
}

func TestServerError_keepsDetailInTheLog(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	cause := &fs.PathError{Op: "open", Path: "/srv/data/notebooks/work/state.db", Err: fs.ErrPermission}

	rec := httptest.NewRecorder()
	h := RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		srv.serverError(w, r, http.StatusInternalServerError, "backup failed", cause, "notebook", "work")
	}))
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/n/work/backup", nil))

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"backup failed"}` {
		t.Errorf("body = %s", got)
	}
	line := lastLine(buf)
	if line["level"] != "ERROR" || line["msg"] != "backup failed" || line["notebook"] != "work" {
		t.Errorf("log line = %v", line)
	}
	if !strings.Contains(fmt.Sprint(line["err"]), "/srv/data/notebooks/work/state.db") {
		t.Errorf("log must keep the full cause, got %v", line["err"])
	}
	if line["request_id"] != rec.Header().Get("X-Request-Id") || line["request_id"] == "" {
		t.Errorf("request_id = %v, header = %q", line["request_id"], rec.Header().Get("X-Request-Id"))
	}
	if line["method"] != "POST" || line["path"] != "/n/work/backup" {
		t.Errorf("method/path = %v %v", line["method"], line["path"])
	}
}

func TestServerError_namesCausesTheClientCanActOn(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	full := &fs.PathError{Op: "write", Path: "/srv/data/x.part", Err: syscall.ENOSPC}
	signed := &url.Error{Op: "Put", URL: "https://s3.example.com/bucket/key?X-Amz-Signature=SIGSECRET", Err: errors.New("EOF")}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/x", nil)
	srv.serverError(rec, req, http.StatusInternalServerError, "write failed", full)
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"write failed: no space left on device"}` {
		t.Errorf("body = %s", got)
	}

	rec = httptest.NewRecorder()
	srv.serverError(rec, req, http.StatusBadGateway, "store failed", signed)
	if rec.Code != http.StatusBadGateway || strings.TrimSpace(rec.Body.String()) != `{"error":"store failed"}` {
		t.Errorf("status = %d body = %s", rec.Code, rec.Body)
	}
	assertNoLeak(t, "log", string(lockedBytes(buf)), "SIGSECRET", "/bucket/key")
	assertLogged(t, buf, "https://s3.example.com")
}

func TestCreateBackup_failureDoesNotLeakPaths(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"index.md": "# Test"}))
	buf := captureServerLog(srv)
	nb := workNotebook(t, srv)
	// The backups directory is a file: nothing can be created in it.
	if err := os.MkdirAll(filepath.Dir(nb.Layout.Backups()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nb.Layout.Backups(), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/n/work/backup", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "backup failed") {
		t.Errorf("body = %s", rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), nb.Layout.Backups(), filepath.Dir(nb.Layout.Vault()))
	assertLogged(t, buf, `"level":"ERROR"`, `"msg":"backup failed"`, `"notebook":"work"`, nb.Layout.Backups())
}

func TestFetchResource_upstreamErrorRedactsURL(t *testing.T) {
	remote := httptest.NewServer(http.NotFoundHandler())
	base := remote.URL
	remote.Close() // nothing listens any more: the dial is refused

	srv := fetchTestServer(t)
	buf := captureServerLog(srv)
	rec := postFetch(t, srv, "work", base+"/private/report.pdf?token=TOPSECRET")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "fetch failed") {
		t.Errorf("body = %s", rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), "TOPSECRET", "/private/report.pdf")
	assertNoLeak(t, "log", string(lockedBytes(buf)), "TOPSECRET", "/private/report.pdf")
	assertLogged(t, buf, `"level":"WARN"`, "fetch resource: upstream error", `"notebook":"work"`, base)
}

func TestUploadResource_storeFailureDoesNotLeakPaths(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	if rec := postResource(t, srv, "work", "first.txt", "text/plain", []byte("first")); rec.Code != http.StatusCreated {
		t.Fatalf("seed upload = %d: %s", rec.Code, rec.Body)
	}
	chmodFor(t, nb.Layout.Resources(), 0o555, 0o755)
	buf := captureServerLog(srv)

	rec := postResource(t, srv, "work", "second.txt", "text/plain", []byte("second"))
	if rec.Code < 500 {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), nb.Layout.Resources())
	assertLogged(t, buf, `"level":"ERROR"`, `"msg":"store failed"`, `"notebook":"work"`, nb.Layout.Resources())

	// The remote-fetch path stores through the same backend.
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("third"))
	}))
	defer remote.Close()
	srv.fetchClient = &http.Client{}
	buf.Reset()
	rec = postFetch(t, srv, "work", remote.URL+"/third.txt")
	if rec.Code < 500 {
		t.Fatalf("fetch status = %d: %s", rec.Code, rec.Body)
	}
	assertNoLeak(t, "fetch response", rec.Body.String(), nb.Layout.Resources())
	assertLogged(t, buf, `"msg":"store failed"`, `"notebook":"work"`)
}

// A staged file that is a symlink to /dev/full opens fine and then
// refuses every write with ENOSPC — a full disk, on demand.
func stageFullDisk(t *testing.T, dir, name string) {
	t.Helper()
	if _, err := os.Stat("/dev/full"); err != nil {
		t.Skip("/dev/full not available")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(dir, name))
	if err := os.Symlink("/dev/full", filepath.Join(dir, name)); err != nil {
		t.Fatal(err)
	}
}

func TestChunkedUpload_writeFailureDoesNotLeakPaths(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	id := mustBeginUpload(t, srv, "big.bin", 4)
	dir := uploadJobDir(nb, id)
	stageFullDisk(t, dir, uploadDataName)
	buf := captureServerLog(srv)

	rec := appendUploadReq(t, srv, "work", id, "0", []byte("data"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "write failed: no space left on device") {
		t.Errorf("body = %s", rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), dir, nb.Layout.Transfers())
	assertLogged(t, buf, `"level":"ERROR"`, `"msg":"write failed"`, `"notebook":"work"`, `"upload":"`+id+`"`)
}

func TestImportJob_writeFailureDoesNotLeakPaths(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	nb := workNotebook(t, srv)
	created := createImportJobReq(t, srv, "work")
	if created.Code != http.StatusCreated {
		t.Fatalf("create = %d: %s", created.Code, created.Body)
	}
	var job struct {
		ID string `json:"id"`
	}
	decodeJSON(t, created, &job)
	dir := importJobDir(nb, job.ID)
	stageFullDisk(t, dir, importDataName)
	buf := captureServerLog(srv)

	rec := appendImportJobReq(t, srv, "work", job.ID, 0, []byte("data"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !strings.Contains(rec.Body.String(), "write failed: no space left on device") {
		t.Errorf("body = %s", rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), dir, nb.Layout.Transfers())
	assertLogged(t, buf, `"level":"ERROR"`, `"msg":"write failed"`, `"notebook":"work"`, `"job":"`+job.ID+`"`)
}

func TestPosterResource_failureDoesNotLeakPaths(t *testing.T) {
	hasFFmpegForTest(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	up := postResource(t, srv, "work", "clip.mp4", "video/mp4", []byte("this is not a video at all"))
	if up.Code != http.StatusCreated {
		t.Skipf("upload of a fake video refused (%d): %s", up.Code, up.Body)
	}
	var meta struct {
		SHA string `json:"sha"`
	}
	decodeJSON(t, up, &meta)
	buf := captureServerLog(srv)

	rec := get(t, srv, "/n/work/resources/"+meta.SHA+"/poster", nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if got := strings.TrimSpace(rec.Body.String()); got != `{"error":"transform failed"}` {
		t.Errorf("body = %s", got)
	}
	assertNoLeak(t, "response", rec.Body.String(), os.TempDir(), filepath.Dir(nb.Layout.Vault()))
	assertLogged(t, buf, `"level":"ERROR"`, `"msg":"transform failed"`, `"notebook":"work"`, `"sha":"`+meta.SHA+`"`)
}

func TestImport_noteWriteFailureDoesNotLeakPaths(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	nb := workNotebook(t, srv)
	archive := buildTarGz(t, map[string]string{"fresh.md": "# Fresh"})
	chmodFor(t, nb.Layout.Vault(), 0o555, 0o755)

	for _, target := range []string{"/n/work/import", "/n/work/note/import"} {
		buf := captureServerLog(srv)
		req := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(archive))
		req.Header.Set("Content-Type", "application/gzip")
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		if !strings.Contains(rec.Body.String(), "write failed") {
			t.Fatalf("%s: status = %d, want a per-note write failure: %s", target, rec.Code, rec.Body)
		}
		assertNoLeak(t, target+" response", rec.Body.String(), nb.Layout.Vault())
		assertLogged(t, buf, `"level":"ERROR"`, "import: note failed", `"op":"write"`, `"notebook":"work"`, `"path":"fresh.md"`)
	}
}

func TestImportVaultFailure(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	r := httptest.NewRequest(http.MethodPost, "/n/work/import", nil)

	if got := srv.importVaultFailure(r, "work", "read", "a.md", fmt.Errorf("a.md: %w", vault.ErrNotFile)); got != "read failed: "+vault.ErrNotFile.Error() {
		t.Errorf("sentinel = %q", got)
	}
	if len(lockedBytes(buf)) != 0 {
		t.Errorf("a sentinel is the client's doing and must not be logged: %s", buf)
	}
	if got := srv.importVaultFailure(r, "work", "read", "a.md", errors.New("open /srv/data/x: permission denied")); got != "read failed" {
		t.Errorf("unknown error = %q", got)
	}
	assertLogged(t, buf, `"level":"ERROR"`, `"op":"read"`, `"path":"a.md"`, "/srv/data/x")
	if got := srv.importVaultFailure(r, "work", "write", "a.md", &fs.PathError{Op: "write", Path: "/srv/x", Err: syscall.ENOSPC}); got != "write failed: no space left on device" {
		t.Errorf("full disk = %q", got)
	}
}

func TestImport_blobStoreFailureDoesNotLeakPaths(t *testing.T) {
	skipIfRoot(t)
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	nb := workNotebook(t, srv)
	if rec := postResource(t, srv, "work", "first.txt", "text/plain", []byte("first")); rec.Code != http.StatusCreated {
		t.Fatalf("seed upload = %d: %s", rec.Code, rec.Body)
	}
	blob := "a brand new attachment"
	archive := buildTarGz(t, map[string]string{"resources/" + shaHex([]byte(blob)): blob})
	chmodFor(t, nb.Layout.Resources(), 0o555, 0o755)
	buf := captureServerLog(srv)

	rec := postImport(t, srv, "work", archive, false)
	if !strings.Contains(rec.Body.String(), "store failed") {
		t.Fatalf("status = %d, want a per-blob store failure: %s", rec.Code, rec.Body)
	}
	assertNoLeak(t, "response", rec.Body.String(), nb.Layout.Resources())
	assertLogged(t, buf, `"level":"ERROR"`, "import: store failed", `"notebook":"work"`, nb.Layout.Resources())
}

func TestProxyIntegrations_unreachableUpstreamRedactsURL(t *testing.T) {
	dead := httptest.NewServer(http.NotFoundHandler())
	host := dead.URL
	dead.Close()

	reg := openTestRegistry(t)
	cfg := config.Config{
		DataDir:     filepath.Join(t.TempDir(), "data"),
		ListenAddr:  ":0",
		AuthMode:    config.AuthNone,
		KarakeepURL: host + "/tenant/KKPATHSECRET",
		KarakeepKey: "kk-test-key",
		SlinkURL:    host + "/tenant/SLPATHSECRET",
		SlinkKey:    "sl-test-key",
	}
	srv := New(cfg, newTestLogger(), reg)
	stopBackgroundOnCleanup(t, srv)
	buf := captureServerLog(srv)

	for _, c := range []struct{ name, path string }{
		{"karakeep test", "/api/v1/integrations/karakeep/test"},
		{"slink test", "/api/v1/integrations/slink/test"},
	} {
		rec := integGet(t, srv, c.path)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "unreachable") {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		assertNoLeak(t, c.name+" response", rec.Body.String(), "PATHSECRET", "/tenant")
		if !strings.Contains(rec.Body.String(), host) {
			t.Errorf("%s: the host should stay visible: %s", c.name, rec.Body)
		}
	}

	if rec := integPostJSON(t, srv, "/api/v1/integrations/karakeep/archive", map[string]string{"url": "https://example.com"}); rec.Code != http.StatusBadGateway {
		t.Errorf("karakeep archive = %d: %s", rec.Code, rec.Body)
	}
	if rec := integPostMultipart(t, srv, "/api/v1/integrations/slink/upload", "a.png", "\x89PNG\r\n\x1a\n"); rec.Code != http.StatusBadGateway {
		t.Errorf("slink upload = %d: %s", rec.Code, rec.Body)
	}
	assertLogged(t, buf, "karakeep proxy: upstream error", "slink proxy: upstream error", host)
	assertNoLeak(t, "log", string(lockedBytes(buf)), "PATHSECRET", "/tenant")
}

func TestFailExportJob_markerIsClientSafe(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	buf := captureServerLog(srv)
	dir := t.TempDir()

	srv.failExportJob(dir, &fs.PathError{Op: "open", Path: "/srv/data/notebooks/work/vault/a.md", Err: fs.ErrPermission})
	b, err := os.ReadFile(filepath.Join(dir, exportErrorName))
	if err != nil || string(b) != "export failed" {
		t.Errorf("marker = %q, %v", b, err)
	}
	assertLogged(t, buf, "export job failed", "/srv/data/notebooks/work/vault/a.md")

	srv.failExportJob(dir, &fs.PathError{Op: "write", Path: "/srv/data/x.part", Err: syscall.ENOSPC})
	if b, _ := os.ReadFile(filepath.Join(dir, exportErrorName)); string(b) != "export failed: no space left on device" {
		t.Errorf("full-disk marker = %q", b)
	}
}
