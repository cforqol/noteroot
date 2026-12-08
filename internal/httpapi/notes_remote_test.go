package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/plugins"
)

func putNoteReq(t *testing.T, srv *Server, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/n/work/note?path="+path, strings.NewReader(body))
	req.Header.Set("X-Request-Id", "req-251")
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	return rr
}

func TestPutNote_withTheOptInTheNoteIsInTheStoreBeforeTheAnswer(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true

	rr := putNoteReq(t, srv, "plain.md", "# Plain body")
	if rr.Code != http.StatusCreated && rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	marker, err := objstore.ReadMarker(t.Context(), srv.offsiteTestStore(t))
	if err != nil {
		t.Fatalf("no store marker: %v", err)
	}
	key := marker.StoreID + "/work/vault/plain.md"
	got, ok := f.Object(key)
	if !ok {
		t.Fatalf("note not at %s; keys %v", key, f.Keys())
	}
	if !strings.Contains(string(got), "# Plain body") {
		t.Fatalf("object = %q", got)
	}
	raw, err := os.ReadFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"))
	if err != nil || strings.TrimSpace(string(raw)) != marker.StoreID {
		t.Fatalf("remembered id %q %v", raw, err)
	}
}

func TestPutNote_withoutTheOptInNothingTouchesTheStore(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv) // S3 is configured, notes are not opted in
	rr := putNoteReq(t, srv, "plain.md", "# Plain body")
	if rr.Code != http.StatusCreated && rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	if keys := f.Keys(); len(keys) != 0 {
		t.Fatalf("the store was used without the opt-in: %v", keys)
	}
}

func TestPutNote_aStoreThatIsNotTheRememberedOneIsRefusedAndNothingIsWritten(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	if err := os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("a", 32)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rr := putNoteReq(t, srv, "plain.md", "# Plain body")
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), "marker_missing") {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	if keys := remoteKeys(f); len(keys) != 0 {
		t.Fatalf("something was written: %v", keys)
	}
	if !strings.Contains(logs.String(), "request_id") {
		t.Errorf("no request id in the log:\n%s", logs)
	}
}

func TestPutNote_storageFailuresAreTypedAndLeakNothing(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	if rr := putNoteReq(t, srv, "first.md", "# one"); rr.Code >= 300 {
		t.Fatalf("setup: %d %s", rr.Code, rr.Body)
	}
	f.Close() // the endpoint disappears
	rr := putNoteReq(t, srv, "second.md", "# two")
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	for _, leak := range []string{offsiteSecret, f.URL, "bkt", "second.md"} {
		if strings.Contains(rr.Body.String(), leak) {
			t.Errorf("the response carries %q: %s", leak, rr.Body)
		}
	}
	if strings.Contains(logs.String(), offsiteSecret) {
		t.Errorf("the log carries a credential")
	}
	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "second.md")); err == nil {
		t.Fatal("the local note was written although the store failed")
	}
	if !strings.Contains(logs.String(), "request_id") {
		t.Errorf("no request id in the log:\n%s", logs)
	}
}

func TestPluginNoteWrite_andImportsUseTheStoreToo(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	store := &pluginNoteStore{s: srv, slug: "work"}
	if err := store.Write(t.Context(), plugins.WriteRequest{Actor: "p", Path: "plug.md", Content: "# from a plugin"}); err != nil {
		t.Fatal(err)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/plug.md") {
		t.Fatalf("plugin note not in the store: %v", f.Keys())
	}
}

func TestImport_withTheOptInEveryNoteReachesTheStore(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	rec := postImport(t, srv, "work", buildTarGz(t, map[string]string{"imp/one.md": "# One"}), false)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/imp/one.md") {
		t.Fatalf("imported note not in the store: %v", f.Keys())
	}
}

func TestImport_dryRunDoesNotNeedTheStore(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	f.Close()
	rec := postImport(t, srv, "work", buildTarGz(t, map[string]string{"imp/one.md": "# One"}), true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func hasKeySuffix(keys []string, suffix string) bool {
	for _, k := range keys {
		if strings.HasSuffix(k, suffix) {
			return true
		}
	}
	return false
}

func TestImportArchive_withTheOptInNotesReachTheStore(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	srv.cfg.DataDir = t.TempDir()
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	rec := postArchive(t, srv, "?dest=Imported&name=export.zip", zipOf(t, richArchive))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if !hasKeySuffix(f.Keys(), "Imported-Export-Hello.md") && !hasKeySuffix(f.Keys(), "Hello.md") {
		t.Fatalf("archive note not in the store: %v", f.Keys())
	}
}

func TestImportArchive_aRefusedStoreFailsTheImportBeforeAnythingIsWritten(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	srv.cfg.DataDir = t.TempDir()
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	_ = os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("b", 32)+"\n"), 0o600)
	rec := postArchive(t, srv, "?dest=Imported&name=export.zip", zipOf(t, richArchive))
	if rec.Code != http.StatusLocked {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if keys := remoteKeys(f); len(keys) != 0 {
		t.Fatalf("written: %v", keys)
	}
}

func TestPutNote_aStoreThatIsDownAtTheFirstWriteIs503AndTheNextWriteRecovers(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	good := srv.cfg.S3Endpoint
	srv.cfg.S3Endpoint = "http://127.0.0.1:1" // nothing listens here
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code != http.StatusServiceUnavailable && rr.Code != http.StatusGatewayTimeout {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	srv.cfg.S3Endpoint = good
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("no recovery: %d %s", rr.Code, rr.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatalf("keys %v", f.Keys())
	}
}

func TestPutNote_aMalformedEndpointIsUnavailableWithoutItsText(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	srv.cfg.S3Endpoint = "://bad endpoint"
	rr := putNoteReq(t, srv, "a.md", "# a")
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), "bad endpoint") {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
}

// stubStore fails every Put with err; it stands in for a remote that answers
// with one fixed class of failure.
type stubStore struct {
	objstore.Store
	err error
}

func (s stubStore) Put(context.Context, string, io.Reader, int64) error { return s.err }

func TestPutNote_storageClassesMapToTheirStatusWithoutDetail(t *testing.T) {
	for _, c := range []struct {
		err  error
		want int
		text string
	}{
		{objstore.ErrAccessDenied, http.StatusBadGateway, "storage access denied"},
		{objstore.ErrTimeout, http.StatusGatewayTimeout, "storage timed out"},
		{objstore.ErrUnavailable, http.StatusServiceUnavailable, "storage unavailable"},
	} {
		srv, _ := drillServer(t)
		withFakeS3(t, srv)
		srv.cfg.S3Notes = true
		srv.notesRemote.store, srv.notesRemote.id = stubStore{err: c.err}, strings.Repeat("c", 32)
		rr := putNoteReq(t, srv, "a.md", "# a")
		if rr.Code != c.want || !strings.Contains(rr.Body.String(), c.text) {
			t.Errorf("%v: status %d %s", c.err, rr.Code, rr.Body)
		}
	}
}

func TestPutNote_anUnreadableRememberedIdIsAStorageErrorNotAClientError(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	// A directory where the id file belongs: the file cannot be read.
	if err := os.Mkdir(filepath.Join(srv.cfg.DataDir, "s3-store-id"), 0o700); err != nil {
		t.Fatal(err)
	}
	rr := putNoteReq(t, srv, "a.md", "# a")
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), "s3-store-id") {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
}

func TestPutNote_aRefusalIsNotCachedSoTheFixTakesEffect(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	idFile := filepath.Join(srv.cfg.DataDir, "s3-store-id")
	_ = os.WriteFile(idFile, []byte(strings.Repeat("a", 32)+"\n"), 0o600)
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code != http.StatusLocked {
		t.Fatalf("first: %d %s", rr.Code, rr.Body)
	}
	_ = os.Remove(idFile) // the owner starts fresh
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("after the fix: %d %s", rr.Code, rr.Body)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatalf("keys %v", f.Keys())
	}
}

func TestPutNote_concurrentFirstWritesCheckTheStoreOnce(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if rr := putNoteReq(t, srv, fmt.Sprintf("n%d.md", i), "# n"); rr.Code >= 300 {
				t.Errorf("write %d: %d %s", i, rr.Code, rr.Body)
			}
		}(i)
	}
	wg.Wait()
	markers := 0
	for _, k := range f.Keys() {
		if k == objstore.MarkerKey {
			markers++
		}
	}
	if markers != 1 || len(remoteKeys(f)) != 8 {
		t.Fatalf("markers %d, keys %v", markers, f.Keys())
	}
}

func TestImport_aRefusedStoreAnswers423AndWritesNothing(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	_ = os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("a", 32)+"\n"), 0o600)
	rec := postImport(t, srv, "work", buildTarGz(t, map[string]string{"imp/one.md": "# One"}), false)
	if rec.Code != http.StatusLocked {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if keys := remoteKeys(f); len(keys) != 0 {
		t.Fatalf("written: %v", keys)
	}
}

func TestPluginNoteWrite_aRefusedStoreFailsTheWrite(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	_ = os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("a", 32)+"\n"), 0o600)
	store := &pluginNoteStore{s: srv, slug: "work"}
	err := store.Write(t.Context(), plugins.WriteRequest{Actor: "p", Path: "plug.md", Content: "# x"})
	if !errors.Is(err, objstore.ErrMarkerMissing) {
		t.Fatalf("err = %v", err)
	}
}

func TestPutNote_theRefusalLogLineCarriesTheRequestId(t *testing.T) {
	srv, logs := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
	_ = os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("a", 32)+"\n"), 0o600)
	putNoteReq(t, srv, "a.md", "# a")
	if !regexp.MustCompile(`note storage: the object store was refused.*request_id=\S+`).MatchString(logs.String()) {
		t.Fatalf("no request id on the refusal line:\n%s", logs)
	}
}
