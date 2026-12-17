package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/plugins"
	"noteroot/internal/vault"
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

// --- trash through the object store (#247) ---

func httpDo(t *testing.T, srv *Server, method, url string, body string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, url, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	return rr
}

// optInServer is a server with S3 notes on and one note already stored.
func optInServer(t *testing.T) (*Server, *objstoretest.FakeS3, *bytes.Buffer, string) {
	t.Helper()
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	rr := putNoteReq(t, srv, "gone.md", "# gone")
	if rr.Code >= 300 {
		t.Fatalf("setup: %d %s", rr.Code, rr.Body)
	}
	var resp struct{ Sha string }
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	return srv, f, logs, resp.Sha
}

func trashKeys(f *objstoretest.FakeS3) []string {
	var out []string
	for _, k := range f.Keys() {
		if strings.Contains(k, "/work/trash/") {
			out = append(out, k)
		}
	}
	return out
}

func TestDeleteNote_theTrashEntryIsInTheStoreBeforeTheVaultObjectGoes(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	rr := httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	if got := trashKeys(f); len(got) != 2 {
		t.Fatalf("trash keys = %v", got)
	}
	if hasKeySuffix(f.Keys(), "/work/vault/gone.md") {
		t.Fatalf("the vault object remains: %v", f.Keys())
	}
}

func TestDeleteNote_aStoreFailureKeepsTheNoteAndAnswers503(t *testing.T) {
	srv, f, logs, sha := optInServer(t)
	f.Close()
	rr := httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	if rr.Code != http.StatusServiceUnavailable || strings.Contains(rr.Body.String(), f.URL) {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "gone.md")); err != nil {
		t.Fatal("the note was removed locally")
	}
	if !regexp.MustCompile(`request_id=\S+`).MatchString(logs.String()) {
		t.Errorf("no request id in the log:\n%s", logs)
	}
}

func TestTrashLifecycle_restoreAndPurgeFollowInTheStore(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	name := firstTrashName(t, srv)
	rr := httpDo(t, srv, http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(name), "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("restore %d %s", rr.Code, rr.Body)
	}
	if len(trashKeys(f)) != 0 || !hasKeySuffix(f.Keys(), "/work/vault/gone.md") {
		t.Fatalf("after restore: %v", f.Keys())
	}
	// trash again, then empty
	sha2 := sha // the restored note has the same bytes
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha2 + `"`})
	if len(trashKeys(f)) != 2 {
		t.Fatalf("keys %v", f.Keys())
	}
	rr = httpDo(t, srv, http.MethodPost, "/n/work/trash/purge?all=1", "", nil)
	if rr.Code != http.StatusOK || len(trashKeys(f)) != 0 {
		t.Fatalf("purge %d %s keys %v", rr.Code, rr.Body, f.Keys())
	}
}

func TestDeleteFolder_everyNoteReachesTheTrashPrefix(t *testing.T) {
	srv, f, _, _ := optInServer(t)
	putNoteReq(t, srv, "dir/a.md", "# a")
	putNoteReq(t, srv, "dir/b.md", "# b")
	rr := httpDo(t, srv, http.MethodDelete, "/n/work/folder?path=dir", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	if got := trashKeys(f); len(got) != 4 {
		t.Fatalf("trash keys = %v", got)
	}
}

func TestTrashFolderRestoreAndDelete_followInTheStore(t *testing.T) {
	srv, f, _, _ := optInServer(t)
	putNoteReq(t, srv, "dir/a.md", "# a")
	httpDo(t, srv, http.MethodDelete, "/n/work/folder?path=dir", "", nil)
	rr := httpDo(t, srv, http.MethodPost, "/n/work/trash/restore-folder?path=dir", "", nil)
	if rr.Code != http.StatusOK || !hasKeySuffix(f.Keys(), "/work/vault/dir/a.md") {
		t.Fatalf("restore-folder %d %s keys %v", rr.Code, rr.Body, f.Keys())
	}
	httpDo(t, srv, http.MethodDelete, "/n/work/folder?path=dir", "", nil)
	rr = httpDo(t, srv, http.MethodDelete, "/n/work/trash/folder?path=dir", "", nil)
	if rr.Code != http.StatusOK || len(trashKeys(f)) != 0 {
		t.Fatalf("trash/folder %d %s keys %v", rr.Code, rr.Body, trashKeys(f))
	}
}

func TestDeleteTrashEntry_removesItFromTheStore(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	rr := httpDo(t, srv, http.MethodDelete, "/n/work/trash?name="+url.QueryEscape(firstTrashName(t, srv)), "", nil)
	if rr.Code != http.StatusOK || len(trashKeys(f)) != 0 {
		t.Fatalf("status %d %s keys %v", rr.Code, rr.Body, trashKeys(f))
	}
}

func TestTrashPurge_aStoreFailureKeepsTheEntryAndSaysSo(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	f.Close()
	rr := httpDo(t, srv, http.MethodPost, "/n/work/trash/purge?all=1", "", nil)
	if rr.Code < 400 {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	nb, _ := srv.reg.Get("work")
	if entries, _ := vault.OpenTrash(vault.Open(nb.Layout.Vault()), nb.Layout.Trash()).List(); len(entries) != 1 {
		t.Fatalf("the local entry is gone: %v", entries)
	}
}

func TestPurgeTrash_withoutDueEntriesNeverTouchesTheStore(t *testing.T) {
	srv, f, _, _ := optInServer(t)
	f.Close() // a store that is down must not slow a purge that has nothing to do
	start := time.Now()
	srv.purgeTrash()
	if time.Since(start) > 2*time.Second {
		t.Fatal("the purge waited on the store")
	}
}

func TestPurgeTrash_dueEntriesLeaveTheStoreToo(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	nb, _ := srv.reg.Get("work")
	days := 1
	nb.Manifest.TrashRetentionDays = &days
	tr := vault.OpenTrash(vault.Open(nb.Layout.Vault()), nb.Layout.Trash())
	entries, _ := tr.List()
	for _, e := range entries { // age the entry past retention
		p := filepath.Join(nb.Layout.Trash(), e.Name+".json")
		var rec map[string]any
		b, _ := os.ReadFile(p)
		_ = json.Unmarshal(b, &rec)
		rec["deletedAt"] = time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
		b, _ = json.Marshal(rec)
		_ = os.WriteFile(p, b, 0o600)
	}
	n := srv.purgeNotebookTrash(context.Background(), nb)
	if n != 1 || len(trashKeys(f)) != 0 {
		t.Fatalf("purged %d, keys %v", n, trashKeys(f))
	}
}

func firstTrashName(t *testing.T, srv *Server) string {
	t.Helper()
	var list struct {
		Entries []struct{ Name string } `json:"entries"`
	}
	rr := httpDo(t, srv, http.MethodGet, "/n/work/trash", "", nil)
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil || len(list.Entries) != 1 {
		t.Fatalf("trash list: %s", rr.Body)
	}
	return list.Entries[0].Name
}

func TestTrashHandlers_aRefusedStoreAnswers423OnEveryMutatingRoute(t *testing.T) {
	for _, c := range []struct{ method, url string }{
		{http.MethodDelete, "/n/work/note?path=gone.md"},
		{http.MethodDelete, "/n/work/folder?path=dir"},
		{http.MethodPost, "/n/work/trash/restore?name=x.md"},
		{http.MethodPost, "/n/work/trash/restore-folder?path=dir"},
		{http.MethodDelete, "/n/work/trash?name=x.md"},
		{http.MethodDelete, "/n/work/trash/folder?path=dir"},
		{http.MethodPost, "/n/work/trash/purge?all=1"},
	} {
		srv, _ := drillServer(t)
		withFakeS3(t, srv)
		srv.cfg.S3Notes = true
		_ = os.MkdirAll(srv.cfg.DataDir, 0o700)
		_ = os.WriteFile(filepath.Join(srv.cfg.DataDir, "s3-store-id"), []byte(strings.Repeat("a", 32)+"\n"), 0o600)
		rr := httpDo(t, srv, c.method, c.url, "", map[string]string{"If-Match": `"x"`})
		if rr.Code != http.StatusLocked {
			t.Errorf("%s %s: status %d %s", c.method, c.url, rr.Code, rr.Body)
		}
	}
}

func TestTrashHandlers_aStoreThatWentDownAnswers503AndKeepsTheEntries(t *testing.T) {
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	name := firstTrashName(t, srv)
	f.Close()
	for _, c := range []struct{ method, url string }{
		{http.MethodDelete, "/n/work/trash?name=" + url.QueryEscape(name)},
		{http.MethodPost, "/n/work/trash/restore?name=" + url.QueryEscape(name)},
		{http.MethodDelete, "/n/work/trash/folder?path=gone.md"},
		{http.MethodPost, "/n/work/trash/purge?all=1"},
	} {
		rr := httpDo(t, srv, c.method, c.url, "", nil)
		// Failed calls count against the store's health: after a few, the
		// store is read-only (#231) and the answer is the 423 of that mode.
		readOnly := rr.Code == http.StatusLocked && strings.Contains(rr.Body.String(), "storage_read_only")
		if rr.Code != http.StatusServiceUnavailable && !readOnly {
			t.Errorf("%s %s: status %d %s", c.method, c.url, rr.Code, rr.Body)
		}
		if strings.Contains(rr.Body.String(), f.URL) {
			t.Errorf("%s %s: the response names the endpoint", c.method, c.url)
		}
	}
	nb, _ := srv.reg.Get("work")
	if es, _ := vault.OpenTrash(vault.Open(nb.Layout.Vault()), nb.Layout.Trash()).List(); len(es) != 1 {
		t.Fatalf("local entries = %v", es)
	}
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "gone.md")); err == nil {
		t.Fatal("a failed restore brought the note back locally")
	}
}

func TestTrashHandlers_aCancelledRequestIsAStorageClassNotAServerFault(t *testing.T) {
	if !isStorageError(context.Canceled) || isStorageError(errors.New("disk full")) {
		t.Fatal("classification")
	}
	srv, f, _, sha := optInServer(t)
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + sha + `"`})
	name := firstTrashName(t, srv)
	_ = f
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req := httptest.NewRequest(http.MethodDelete, "/n/work/trash?name="+url.QueryEscape(name), nil).WithContext(ctx)
	rr := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rr, req)
	if rr.Code >= 500 {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	nb, _ := srv.reg.Get("work")
	if es, _ := vault.OpenTrash(vault.Open(nb.Layout.Vault()), nb.Layout.Trash()).List(); len(es) != 1 {
		t.Fatalf("the entry was removed by a cancelled request: %v", es)
	}
}

// --- cold cache reads and rebuild (#248) ---

type countingRT struct{ n atomic.Int32 }

func (c *countingRT) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// wipeCache removes every note of the notebook from the local disk, as a
// fresh machine would have.
func wipeCache(t *testing.T, srv *Server) {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	ents, _ := os.ReadDir(nb.Layout.Vault())
	for _, e := range ents {
		if e.Name() == ".git" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(nb.Layout.Vault(), e.Name())); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.RemoveAll(nb.Layout.Trash())
	// a fresh disk has no completion markers either
	_ = os.Remove(filepath.Join(nb.Layout.App(), "cache-vault.done"))
	_ = os.Remove(filepath.Join(nb.Layout.App(), "cache-trash.done"))
}

func countedServer(t *testing.T) (*Server, *objstoretest.FakeS3, *countingRT) {
	t.Helper()
	srv, _ := drillServer(t)
	rt := &countingRT{}
	srv.transport = rt
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	return srv, f, rt
}

func TestGetNote_aWarmCacheMakesNoStoreRequest(t *testing.T) {
	srv, _, rt := countedServer(t)
	if rr := putNoteReq(t, srv, "warm.md", "# warm"); rr.Code >= 300 {
		t.Fatalf("setup %d %s", rr.Code, rr.Body)
	}
	srv.hydrateCold(context.Background()) // a notebook is warm once its cache is marked complete
	before := rt.n.Load()
	for _, u := range []string{"/n/work/note?path=warm.md", "/n/work/raw?path=warm.md", "/n/work/tree"} {
		if rr := httpDo(t, srv, http.MethodGet, u, "", nil); rr.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", u, rr.Code, rr.Body)
		}
	}
	if n := rt.n.Load() - before; n != 0 {
		t.Fatalf("%d store requests for warm reads", n)
	}
}

func TestGetNote_aColdNoteComesFromTheStoreOnceThenFromTheCache(t *testing.T) {
	srv, _, rt := countedServer(t)
	putNoteReq(t, srv, "cold.md", "# cold body")
	wipeCache(t, srv)
	rr := httpDo(t, srv, http.MethodGet, "/n/work/raw?path=cold.md", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "# cold body") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	after := rt.n.Load()
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/raw?path=cold.md", "", nil); rr.Code != http.StatusOK {
		t.Fatalf("second: %d", rr.Code)
	}
	if rt.n.Load() != after {
		t.Fatal("the second read went to the store")
	}
}

func TestGetNote_aWarmNoteIsServedWhileTheStoreIsDown(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "warm.md", "# warm")
	f.Close()
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/note?path=warm.md", "", nil); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestGetTree_aColdDiskIsListedFromTheStore(t *testing.T) {
	srv, _, _ := countedServer(t)
	putNoteReq(t, srv, "a.md", "# a")
	putNoteReq(t, srv, "dir/b.md", "# b")
	wipeCache(t, srv)
	rr := httpDo(t, srv, http.MethodGet, "/n/work/tree", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "dir/b.md") || !strings.Contains(rr.Body.String(), `"a.md"`) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestGetTree_aColdDiskWithTheStoreDownIs503NotAnEmptyNotebook(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "a.md", "# a")
	wipeCache(t, srv)
	f.Close()
	rr := httpDo(t, srv, http.MethodGet, "/n/work/tree", "", nil)
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestStartup_aFreshDiskIsRebuiltFromTheStoreAndSearchWorks(t *testing.T) {
	srv, _, _ := countedServer(t)
	putNoteReq(t, srv, "findme.md", "# Zebra crossing\n\nuniqueneedle")
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=findme.md", "", map[string]string{"If-Match": `"` + etagFor(t, srv, "findme.md") + `"`})
	putNoteReq(t, srv, "keep.md", "# Zebra keep\n\nneedletwo")
	wipeCache(t, srv)

	srv.hydrateCold(context.Background())

	nb, _ := srv.reg.Get("work")
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "keep.md")); err != nil {
		t.Fatalf("the note is not back: %v", err)
	}
	if entries, _ := vault.OpenTrash(vault.Open(nb.Layout.Vault()), nb.Layout.Trash()).List(); len(entries) != 1 {
		t.Fatalf("the trash is not back: %v", entries)
	}
	rr := httpDo(t, srv, http.MethodGet, "/n/work/search?q=needletwo", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "keep.md") {
		t.Fatalf("search %d %s", rr.Code, rr.Body)
	}
}

func etagFor(t *testing.T, srv *Server, rel string) string {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), rel))
	if err != nil {
		t.Fatal(err)
	}
	return etagOf(b)
}

func TestStartup_hydrationLeavesAWarmDiskAloneAndFailsSoftly(t *testing.T) {
	srv, f, rt := countedServer(t)
	putNoteReq(t, srv, "a.md", "# a")
	srv.hydrateCold(context.Background()) // no marker yet: this one fills it and records that
	before := rt.n.Load()
	srv.hydrateCold(context.Background())
	if rt.n.Load() != before {
		t.Fatal("a warm notebook asked the store at start")
	}
	wipeCache(t, srv)
	f.Close()
	srv.hydrateCold(context.Background()) // must log and return, not panic or hang
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/tree", "", nil); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
}

func TestStartup_withoutTheOptInNothingIsHydrated(t *testing.T) {
	srv, f, rt := countedServer(t)
	srv.cfg.S3Notes = false
	_ = f
	srv.hydrateCold(context.Background())
	if rt.n.Load() != 0 {
		t.Fatal("the store was contacted without the opt-in")
	}
}

func TestNew_withTheOptInAnEmptyCacheIsFilledInTheBackground(t *testing.T) {
	srv, _, _ := countedServer(t)
	putNoteReq(t, srv, "boot.md", "# boot")
	wipeCache(t, srv)
	second := New(srv.cfg, newTestLogger(), srv.reg)
	stopBackgroundOnCleanup(t, second)
	t.Cleanup(func() { _ = second.Shutdown(context.Background()) })
	nb, _ := srv.reg.Get("work")
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "boot.md")); err == nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the cache was not filled at start")
}

func TestListTrash_aColdTrashComesFromTheStoreAndAFailureIsNotAnEmptyTrash(t *testing.T) {
	srv, f, _ := countedServer(t)
	putNoteReq(t, srv, "gone.md", "# gone")
	httpDo(t, srv, http.MethodDelete, "/n/work/note?path=gone.md", "", map[string]string{"If-Match": `"` + etagFor(t, srv, "gone.md") + `"`})
	wipeCache(t, srv)
	rr := httpDo(t, srv, http.MethodGet, "/n/work/trash", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "gone.md") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	wipeCache(t, srv)
	f.Close()
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/trash", "", nil); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("store down: %d %s", rr.Code, rr.Body)
	}
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/trash/note?name=gone.md", "", nil); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("trash note, store down: %d %s", rr.Code, rr.Body)
	}
}

func TestTree_aReadBeforeTheTreeStillListsTheWholeColdNotebook(t *testing.T) {
	srv, _, _ := countedServer(t)
	putNoteReq(t, srv, "a.md", "# a")
	putNoteReq(t, srv, "b.md", "# b")
	wipeCache(t, srv)
	if rr := httpDo(t, srv, http.MethodGet, "/n/work/raw?path=a.md", "", nil); rr.Code != http.StatusOK {
		t.Fatalf("raw %d", rr.Code)
	}
	rr := httpDo(t, srv, http.MethodGet, "/n/work/tree", "", nil)
	if !strings.Contains(rr.Body.String(), `"b.md"`) {
		t.Fatalf("the tree hides b.md: %s", rr.Body)
	}
}
