package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
)

// The verified local cleanup (#358, D2): attachment copies only, only what the
// object store provably holds, only on the owner's explicit request.

const (
	cleanupPath = "/api/v1/storage/cleanup"
	declinePath = "/api/v1/storage/cleanup/decline"
)

// cEnv is an external-mode server with an open offer, the attachment both on
// disk and (under the bare sha, the key the live reader uses) in the store.
type cEnv struct {
	*localEnv
	writes atomic.Int32
	fail   func(r *http.Request) int
}

func cleanupEnv(t *testing.T) *cEnv {
	t.Helper()
	e := &cEnv{localEnv: newLocalEnv(t)}
	e.srv.cfg.S3Notes = true
	ob := e.srv.openOffsite(context.Background()) // the store's marker, as the move left it
	if ob.err != nil {
		t.Fatal(ob.err)
	}
	e.putStore(t, e.sha, "picture")
	mustWriteMode(t, e.localEnv, storecfg.Mode{Mode: storecfg.ModeExternal, CleanupOffer: &storecfg.CleanupOffer{At: time.Now().UTC()}})
	e.s3.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut || r.Method == http.MethodDelete {
			e.writes.Add(1)
		}
		if e.fail != nil {
			return e.fail(r)
		}
		return 0
	}
	t.Cleanup(func() { e.s3.Inject = nil })
	return e
}

func (e *cEnv) putStore(t *testing.T, key, body string) {
	t.Helper()
	if err := e.srv.offsiteTestStore(t).Put(context.Background(), key, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
}

func (e *cEnv) blobFile() string {
	return filepath.Join(e.nb.Layout.Resources(), e.sha[:2], e.sha)
}

func (e *cEnv) offered(t *testing.T) bool {
	t.Helper()
	m, _, err := storecfg.ReadMode(e.srv.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return m.CleanupOffer != nil
}

func (e *cEnv) wantBlob(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(e.blobFile()); err != nil {
		t.Fatalf("the local copy is gone: %v", err)
	}
}

func TestCleanup_statusShowsTheOfferWithCountsOfWhatIsOnDisk(t *testing.T) {
	e := cleanupEnv(t)
	c, _ := e.ask(t)["cleanup"].(map[string]any)
	if c == nil || c["offered"] != true || c["files"] != float64(1) || c["bytes"] != float64(len("picture")) {
		t.Fatalf("%v", c)
	}
}

func TestCleanup_statusShowsNothingWithoutAnOffer(t *testing.T) {
	e := newLocalEnv(t)
	if _, ok := e.ask(t)["cleanup"]; ok {
		t.Fatal("a cleanup is shown without an offer")
	}
}

func TestCleanup_statusReportsUnreadableDirectoriesWithoutAPath(t *testing.T) {
	e := cleanupEnv(t)
	if err := os.Chmod(filepath.Dir(e.blobFile()), 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(filepath.Dir(e.blobFile()), 0o755) })
	c, _ := e.ask(t)["cleanup"].(map[string]any)
	if c == nil || c["offered"] != true || c["error"] == nil || strings.Contains(c["error"].(string), e.srv.cfg.DataDir) {
		t.Fatalf("%v", c)
	}
}

func TestCleanup_equalCopiesAreRemovedTheOfferEndsAndNothingElseChanges(t *testing.T) {
	e := cleanupEnv(t)
	note := filepath.Join(e.nb.Layout.Vault(), "sub dir", "my note é.md")
	trash := filepath.Join(e.nb.Layout.Trash(), "old.md")
	e.writes.Store(0)
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["removed"] != float64(1) || resp["skipped"] != float64(0) || resp["failed"] != float64(0) || resp["done"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	if _, err := os.Lstat(e.blobFile()); !os.IsNotExist(err) {
		t.Fatal("the copy is still there")
	}
	for _, p := range []string{note, trash} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%v", err)
		}
	}
	if e.offered(t) {
		t.Fatal("the offer stayed after everything was removed")
	}
	if _, ok := e.ask(t)["cleanup"]; ok {
		t.Fatal("status still shows the offer")
	}
	if e.writes.Load() != 0 {
		t.Fatal("the cleanup wrote to the object store")
	}
	if e.object(t, e.sha) != "picture" {
		t.Fatal("the stored copy changed")
	}
	if strings.Contains(e.logs.String(), e.sha) {
		t.Fatal("a key reached the log")
	}
}

func TestCleanup_aRerunAfterSuccessChangesNothing(t *testing.T) {
	e := cleanupEnv(t)
	e.post(t, cleanupPath, `{"confirm":true}`)
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusConflict || resp["code"] != "cleanup_not_offered" {
		t.Fatalf("%d %v", code, resp)
	}
}

func TestCleanup_oneByteDifferenceKeepsTheFileAndTheOffer(t *testing.T) {
	e := cleanupEnv(t)
	e.putStore(t, e.sha, "picturX")
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["removed"] != float64(0) || resp["skipped"] != float64(1) || resp["done"] != false {
		t.Fatalf("%d %v", code, resp)
	}
	e.wantBlob(t)
	if !e.offered(t) {
		t.Fatal("the offer ended while a copy is left")
	}
}

func TestCleanup_aMissingStoreCopyKeepsTheFile(t *testing.T) {
	e := cleanupEnv(t)
	if err := e.srv.offsiteTestStore(t).Delete(context.Background(), e.sha); err != nil {
		t.Fatal(err)
	}
	// a copy under a scoped key is not what the live reader asks for
	e.putStore(t, "store/work/blobs/"+e.sha, "picture")
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["skipped"] != float64(1) || resp["removed"] != float64(0) {
		t.Fatalf("%d %v", code, resp)
	}
	e.wantBlob(t)
}

func TestCleanup_aSymlinkIsLeftAlone(t *testing.T) {
	e := cleanupEnv(t)
	target := filepath.Join(t.TempDir(), "t")
	if err := os.WriteFile(target, []byte("picture"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(e.blobFile()); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, e.blobFile()); err != nil {
		t.Skip("no symlinks here")
	}
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["removed"] != float64(0) || resp["skipped"] != float64(1) {
		t.Fatalf("%d %v", code, resp)
	}
	e.wantBlob(t)
	if _, err := os.Stat(target); err != nil {
		t.Fatal("the target was removed")
	}
}

func TestCleanup_aStoreFailureMidwayReportsItAndARerunResumes(t *testing.T) {
	e := cleanupEnv(t)
	other := "second picture"
	sum := shaOf([]byte(other))
	e.putStore(t, sum, other)
	p := filepath.Join(e.nb.Layout.Resources(), sum[:2], sum)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	gets := 0
	e.writes.Store(0)
	e.fail = func(r *http.Request) int {
		if r.Method == http.MethodGet && !strings.Contains(r.URL.RawQuery, "list-type") && !strings.Contains(r.URL.Path, ".noteroot") {
			if gets++; gets == 2 {
				return http.StatusForbidden
			}
		}
		return 0
	}
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusBadGateway || resp["code"] != "cleanup_incomplete" {
		t.Fatalf("%d %v", code, resp)
	}
	if resp["removed"] != float64(1) || resp["failed"] != float64(1) || resp["done"] != false || resp["left"] != float64(1) {
		t.Fatalf("%v", resp)
	}
	if !e.offered(t) {
		t.Fatal("the offer ended with a copy left")
	}
	e.fail = nil
	code, resp = e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["removed"] != float64(1) || resp["done"] != true || e.offered(t) {
		t.Fatalf("%d %v offer %v", code, resp, e.offered(t))
	}
	if e.writes.Load() != 0 {
		t.Fatal("the cleanup wrote to the object store")
	}
}

func TestCleanup_isRefusedWithoutConfirmAndChangesNothing(t *testing.T) {
	e := cleanupEnv(t)
	for _, body := range []string{``, `{}`, `{"confirm":false}`} {
		code, resp := e.post(t, cleanupPath, body)
		if code != http.StatusBadRequest || resp["code"] != "confirm_required" {
			t.Fatalf("%q: %d %v", body, code, resp)
		}
	}
	if code, _ := e.post(t, cleanupPath, `{`); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", code)
	}
	e.wantBlob(t)
	if !e.offered(t) {
		t.Fatal("the offer ended")
	}
}

func TestCleanup_refusalsLeaveEverythingInPlace(t *testing.T) {
	cases := map[string]struct {
		setup  func(t *testing.T, e *cEnv)
		reason string
	}{
		"not external": {func(t *testing.T, e *cEnv) { e.srv.cfg.S3Notes = false }, "mode_not_external"},
		"store read-only": {func(t *testing.T, e *cEnv) {
			for i := 0; i < 100; i++ {
				e.srv.storeHealth.Report(objstore.ErrUnavailable)
			}
			if ro, _ := e.srv.storeHealth.ReadOnly(); !ro {
				t.Fatal("the store did not go read-only")
			}
		}, "store_read_only"},
		"migration record on disk": {func(t *testing.T, e *cEnv) {
			m := storecfg.Migration{Kind: storecfg.KindToExternal, Dest: e.srv.configuredLocation(), SrcID: newStoreID, DstID: strings.Repeat("ab", 16), State: storecfg.MigrationRunning}
			if err := storecfg.WriteMigration(e.srv.cfg.DataDir, m); err != nil {
				t.Fatal(err)
			}
		}, "change_recorded"},
		"migration running": {func(t *testing.T, e *cEnv) {
			e.srv.migr.mu.Lock()
			e.srv.migr.m = storecfg.Migration{State: storecfg.MigrationRunning}
			e.srv.migr.mu.Unlock()
			e.srv.migr.active.Store(true)
			t.Cleanup(func() { e.srv.migr.active.Store(false) })
		}, "change_recorded"},
		"change queued": {func(t *testing.T, e *cEnv) { mustPending(t, e.localEnv) }, "change_recorded"},
		"conversion running": {func(t *testing.T, e *cEnv) {
			e.srv.enc.mu.Lock()
			e.srv.enc.jobs = map[string]*encJob{e.nb.Manifest.Slug: {State: jobRunning}}
			e.srv.enc.mu.Unlock()
			t.Cleanup(func() {
				e.srv.enc.mu.Lock()
				e.srv.enc.jobs = nil
				e.srv.enc.mu.Unlock()
			})
		}, "conversion_running"},
		"no offer": {func(t *testing.T, e *cEnv) {
			mustWriteMode(t, e.localEnv, storecfg.Mode{Mode: storecfg.ModeExternal})
		}, ""},
		"s3 not configured": {func(t *testing.T, e *cEnv) { e.srv.cfg.S3Endpoint = "" }, "mode_not_external"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := cleanupEnv(t)
			tc.setup(t, e)
			e.writes.Store(0)
			code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
			if code != http.StatusConflict {
				t.Fatalf("%d %v", code, resp)
			}
			if tc.reason == "" && resp["code"] != "cleanup_not_offered" || tc.reason != "" && resp["reason"] != tc.reason {
				t.Fatalf("%v, want reason %q", resp, tc.reason)
			}
			e.wantBlob(t)
			if e.writes.Load() != 0 {
				t.Fatal("the object store was written")
			}
		})
	}
}

func TestCleanup_anUnreachableStoreRefusesBeforeAnythingIsRemoved(t *testing.T) {
	e := cleanupEnv(t)
	e.fail = func(*http.Request) int { return http.StatusServiceUnavailable }
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code < 500 || resp["reason"] == nil {
		t.Fatalf("%d %v", code, resp)
	}
	e.wantBlob(t)
}

func TestCleanup_aStoreThatIsNotThisServersIsNoProof(t *testing.T) {
	e := cleanupEnv(t)
	if err := e.srv.offsiteTestStore(t).Delete(context.Background(), objstore.MarkerKey); err != nil {
		t.Fatal(err)
	}
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code < 500 || resp["reason"] != "marker_missing" {
		t.Fatalf("%d %v", code, resp)
	}
	e.wantBlob(t)
}

func TestCleanup_declineEndsTheOfferAndIsIdempotent(t *testing.T) {
	e := cleanupEnv(t)
	for i := 0; i < 2; i++ {
		if code, resp := e.post(t, declinePath, ``); code != http.StatusOK || resp["declined"] != true {
			t.Fatalf("%d %v", code, resp)
		}
	}
	if e.offered(t) {
		t.Fatal("the offer stayed")
	}
	if m, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir); m.Mode != storecfg.ModeExternal {
		t.Fatalf("the mode changed: %+v", m)
	}
	e.wantBlob(t)
}

func TestCleanup_aBrokenModeFileIsAnErrorNotARemoval(t *testing.T) {
	e := cleanupEnv(t)
	if err := os.WriteFile(filepath.Join(e.srv.cfg.DataDir, storecfg.ModeFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.post(t, cleanupPath, `{"confirm":true}`); code != http.StatusInternalServerError {
		t.Fatalf("%d", code)
	}
	if code, _ := e.post(t, declinePath, ``); code != http.StatusInternalServerError {
		t.Fatalf("%d", code)
	}
	e.wantBlob(t)
}

func TestCleanup_anOfferThatCannotBeClearedIsReportedAfterTheRemoval(t *testing.T) {
	e := cleanupEnv(t)
	dir := e.srv.cfg.DataDir
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	code, resp := e.post(t, cleanupPath, `{"confirm":true}`)
	if code != http.StatusOK || resp["removed"] != float64(1) || resp["offerKept"] != true {
		t.Fatalf("%d %v", code, resp)
	}
}

func TestCleanup_theRoutesRefuseAFormPost(t *testing.T) {
	e := cleanupEnv(t)
	for _, p := range []string{cleanupPath, declinePath} {
		rr := httpDo(t, e.srv, http.MethodPost, p, `confirm=true`, map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if rr.Code < 400 {
			t.Fatalf("%s: %d", p, rr.Code)
		}
	}
	e.wantBlob(t)
}

func TestCleanupRun_dropsTheAskCache(t *testing.T) {
	e := cleanupEnv(t)
	e.srv.askCache.set(true)
	if code, _ := e.post(t, cleanupPath, `{"confirm":true}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if e.srv.askCache.val != nil {
		t.Fatal("the cleanup kept the cache")
	}
}
