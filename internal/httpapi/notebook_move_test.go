package httpapi

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/objstore"
)

// Notebook rename with the object store opt-in (#279, part of #249): the
// notebook's prefix in the store follows its slug.

func keysWith(keys []string, sub string) []string {
	var out []string
	for _, k := range keys {
		if strings.Contains(k, sub) {
			out = append(out, k)
		}
	}
	return out
}

func renameNb(t *testing.T, srv *Server, to string) int {
	t.Helper()
	rec := notebookReq(t, srv, http.MethodPatch, "/api/v1/notebooks/work", `{"slug":"`+to+`"}`)
	return rec.Code
}

func TestRenameNotebook_theStorePrefixFollowsTheSlug(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	if notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"other"}`).Code != http.StatusCreated {
		t.Fatal("create other")
	}
	if rr := putNoteReq(t, srv, "a.md", "# a"); rr.Code >= 300 {
		t.Fatalf("setup %d %s", rr.Code, rr.Body)
	}
	putStoreObject(t, srv, "other", "vault/o.md", "# other")
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	keys := f.Keys()
	if len(keysWith(keys, "/work/")) != 0 {
		t.Fatalf("objects stay under the old slug: %v", keysWith(keys, "/work/"))
	}
	if !hasKeySuffix(keys, "/play/vault/a.md") {
		t.Fatalf("note missing under the new slug: %v", keys)
	}
	if !hasKeySuffix(keys, "/other/vault/o.md") {
		t.Fatalf("another notebook was touched: %v", keys)
	}
	// a write after the rename goes to the new prefix
	req := httpDo(t, srv, http.MethodPut, "/n/play/note?path=b.md", "# b", nil)
	if req.Code >= 300 || !hasKeySuffix(f.Keys(), "/play/vault/b.md") {
		t.Fatalf("write after rename: %d %v", req.Code, f.Keys())
	}
}

func TestRenameNotebook_aFailedStoreChangesNothing(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	before := len(f.Keys())
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/play/") {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	rec := notebookReq(t, srv, http.MethodPatch, "/api/v1/notebooks/work", `{"slug":"play"}`)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d %s", rec.Code, rec.Body)
	}
	if _, ok := srv.reg.Get("work"); !ok {
		t.Fatal("the notebook left its slug")
	}
	if _, ok := srv.reg.Get("play"); ok {
		t.Fatal("the new slug exists")
	}
	if len(keysWith(f.Keys(), "/play/")) != 0 || len(f.Keys()) != before {
		t.Fatalf("store changed: %v", f.Keys())
	}
	if httpDo(t, srv, http.MethodGet, "/n/work/note?path=a.md", "", nil).Code != http.StatusOK {
		t.Fatal("the notebook no longer serves under the old slug")
	}
	if strings.Contains(rec.Body.String(), f.URL) || strings.Contains(logs.String(), offsiteSecret) {
		t.Fatal("endpoint or credential leaked")
	}
}

func TestRenameNotebook_aLocalFailureDropsTheCopies(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	if notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"taken"}`).Code != http.StatusCreated {
		t.Fatal("create")
	}
	if code := renameNb(t, srv, "taken"); code != http.StatusConflict {
		t.Fatalf("want 409, got %d", code)
	}
	if code := renameNb(t, srv, "Bad_Slug"); code != http.StatusBadRequest {
		t.Fatalf("want 400, got %d", code)
	}
	if got := keysWith(f.Keys(), "/taken/"); len(got) != 0 {
		t.Fatalf("copies under a refused name: %v", got)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatal("the original was removed")
	}
}

func TestRenameNotebook_aLocalRenameThatFailsAfterTheCopyDropsTheCopies(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	nb, _ := srv.reg.Get("work")
	// a directory the registry does not know occupies the new name
	if err := os.Mkdir(filepath.Join(filepath.Dir(nb.Layout.Root()), "play"), 0o755); err != nil {
		t.Fatal(err)
	}
	if code := renameNb(t, srv, "play"); code != http.StatusConflict {
		t.Fatalf("want 409, got %d", code)
	}
	if got := keysWith(f.Keys(), "/play/"); len(got) != 0 {
		t.Fatalf("copies left after the local failure: %v", got)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatal("original lost")
	}
}

func TestRenameNotebook_foreignObjectsAtTheNewNameAreAConflict(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	putStoreObject(t, srv, "play", "vault/stranger.md", "x") // left by something else
	if code := renameNb(t, srv, "play"); code != http.StatusConflict {
		t.Fatalf("want 409, got %d", code)
	}
	if _, ok := srv.reg.Get("work"); !ok {
		t.Fatal("the notebook moved")
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatal("source lost")
	}
}

func TestRenameNotebook_aFailedDeleteOfTheOldObjectsIsLoggedNotReturned(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodDelete {
			return http.StatusInternalServerError
		}
		return 0
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if !strings.Contains(logs.String(), "notebook rename: old objects remain") {
		t.Fatalf("no WARN for the stale objects:\n%s", logs)
	}
	if !hasKeySuffix(f.Keys(), "/play/vault/a.md") {
		t.Fatal("new object missing")
	}
}

func TestRenameNotebook_withoutTheOptInTheStoreIsNotCalled(t *testing.T) {
	srv, f, rt := countedServer(t)
	srv.cfg.S3Notes = false
	before := rt.n.Load()
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if n := rt.n.Load() - before; n != 0 || len(f.Keys()) != 0 {
		t.Fatalf("%d store requests, keys %v", n, f.Keys())
	}
}

func TestRenameNotebook_theSameSlugMakesNoStoreRequest(t *testing.T) {
	srv, _, rt := countedServer(t)
	before := rt.n.Load()
	if code := renameNb(t, srv, "work"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if rt.n.Load() != before {
		t.Fatal("store called for a no-op rename")
	}
}

// Notebook delete with the object store opt-in (#280): the notebook's
// objects move under the archive prefix, nothing is erased, and a notebook
// created later under the same slug starts empty.

func deleteNb(t *testing.T, srv *Server) *httptest.ResponseRecorder {
	t.Helper()
	return notebookReq(t, srv, http.MethodDelete, "/api/v1/notebooks/work", "")
}

func TestDeleteNotebook_theObjectsMoveToTheArchivePrefix(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"other"}`)
	putNoteReq(t, srv, "a.md", "# a")
	putStoreObject(t, srv, "other", "vault/o.md", "# other")
	rec := deleteNb(t, srv)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	var resp struct{ Archived string }
	decodeJSON(t, rec, &resp)
	name := filepath.Base(resp.Archived) // the local archive name: slug and unix time
	keys := f.Keys()
	if len(keysWith(keys, "/work/")) != 0 {
		t.Fatalf("live prefix not empty: %v", keysWith(keys, "/work/"))
	}
	if !hasKeySuffix(keys, "/archived_notebooks/"+name+"/vault/a.md") {
		t.Fatalf("archived note missing (%s): %v", name, keys)
	}
	if !hasKeySuffix(keys, "/other/vault/o.md") {
		t.Fatalf("another notebook was touched: %v", keys)
	}
	// the same slug again starts empty and hydrates nothing old
	if notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"work"}`).Code != http.StatusCreated {
		t.Fatal("create again")
	}
	nb, _ := srv.reg.Get("work")
	srv.hydrateCold(t.Context())
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "a.md")); err == nil {
		t.Fatal("the deleted notebook's note came back")
	}
}

func TestDeleteNotebook_aFailedStoreKeepsTheNotebook(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	before := f.Keys()
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "archived_notebooks") {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	if rec := deleteNb(t, srv); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("want 503, got %d %s", rec.Code, rec.Body)
	}
	if _, ok := srv.reg.Get("work"); !ok {
		t.Fatal("the notebook is gone")
	}
	if len(f.Keys()) != len(before) {
		t.Fatalf("store changed: %v", f.Keys())
	}
	if httpDo(t, srv, http.MethodGet, "/n/work/note?path=a.md", "", nil).Code != http.StatusOK {
		t.Fatal("the notebook no longer serves")
	}
}

func TestDeleteNotebook_aFailedDeleteOfTheOldObjectsIsLogged(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodDelete {
			return http.StatusInternalServerError
		}
		return 0
	}
	if rec := deleteNb(t, srv); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d", rec.Code)
	}
	if !strings.Contains(logs.String(), "notebook delete: old objects remain") {
		t.Fatalf("no WARN:\n%s", logs)
	}
}

func TestDeleteNotebook_withoutTheOptInTheStoreIsNotCalled(t *testing.T) {
	srv, f, rt := countedServer(t)
	srv.cfg.S3Notes = false
	before := rt.n.Load()
	if rec := deleteNb(t, srv); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d", rec.Code)
	}
	if rt.n.Load() != before || len(f.Keys()) != 0 {
		t.Fatal("store called without the opt-in")
	}
}

func TestRenameNotebook_anEncryptedNotebookKeepsItsSealedObjectsUnderTheNewSlug(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.encParams = fastKDF
	nb, _ := srv.reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
		if moved, ok := srv.reg.Get("play"); ok {
			for _, r := range moved.Layout.CryptRoots() {
				crypt.Keys.Disable(r)
			}
		}
	})
	putNoteReq(t, srv, "a.md", "alpha TOP-SECRET")
	enableEnc(t, srv)
	n := len(keysWith(f.Keys(), "/work/vault/"))
	if n == 0 {
		t.Fatalf("no sealed objects: %v", f.Keys())
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if len(keysWith(f.Keys(), "/work/")) != 0 || len(keysWith(f.Keys(), "/play/vault/")) != n {
		t.Fatalf("the sealed objects did not follow: %v", f.Keys())
	}
	for _, k := range keysWith(f.Keys(), "/play/vault/") {
		b, _ := f.Object(k)
		if strings.Contains(string(b), "TOP-SECRET") || !crypt.IsEncrypted(b) {
			t.Fatalf("object %s is not ciphertext", k)
		}
	}
}

func TestRenameNotebook_aLeftoverOfAFailedDeleteIsCleanedBeforeTheSlugIsUsedAgain(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodDelete {
			return http.StatusInternalServerError
		}
		return 0
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if len(keysWith(f.Keys(), "/work/")) == 0 {
		t.Fatal("setup: the failed delete left nothing behind")
	}
	// the store refuses the cleanup: the slug cannot be used yet
	if rec := notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"work"}`); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("create while the leftover cannot be removed: %d %s", rec.Code, rec.Body)
	}
	if _, ok := srv.reg.Get("work"); ok {
		t.Fatal("the notebook was created over the leftover")
	}
	f.Inject = nil
	if rec := notebookReq(t, srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"work"}`); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	if got := keysWith(f.Keys(), "/work/"); len(got) != 0 {
		t.Fatalf("the old objects came back: %v", got)
	}
	nb, _ := srv.reg.Get("work")
	srv.hydrateCold(t.Context())
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "a.md")); err == nil {
		t.Fatal("an old note came back on a cold fill")
	}
	if !hasKeySuffix(f.Keys(), "/play/vault/a.md") {
		t.Fatal("the renamed notebook lost its note")
	}
}

func TestStoreCleanup_runsAtStartAndNeverTouchesALiveNotebook(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	_, id, err := srv.remoteStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	putStoreObject(t, srv, "gone", "vault/x.md", "x")
	srv.noteCleanupAdd(id + "/gone/")
	srv.noteCleanupAdd(id + "/work/") // a live notebook: must be refused
	if err := srv.runStoreCleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(srv.cleanupLoad()) != 0 {
		t.Fatalf("entries remain: %v", srv.cleanupLoad())
	}
	if hasKeySuffix(f.Keys(), "/gone/vault/x.md") {
		t.Fatal("the abandoned prefix was not cleaned")
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatal("a live notebook was erased")
	}
	if !strings.Contains(logs.String(), "store cleanup") {
		t.Fatalf("no log line:\n%s", logs)
	}
}

func TestStoreCleanup_onlyWholeNotebookPrefixesAreEverEmptied(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	_, id, err := srv.remoteStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	putStoreObject(t, srv, "gone", "vault/x.md", "x")
	srv.noteCleanupAdd(id + "/work/vault/")         // a sub prefix of a live notebook
	srv.noteCleanupAdd(id + "/")                    // the whole store
	srv.noteCleanupAdd(id + "/archived_notebooks/") // the archive of deleted notebooks
	srv.noteCleanupAdd("other-store/work/")         // another store
	srv.noteCleanupAdd(id + "/gone/vault")          // no trailing slash
	before := len(f.Keys())
	if err := srv.runStoreCleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(f.Keys()) != before {
		t.Fatalf("a bad entry deleted objects: %d -> %d", before, len(f.Keys()))
	}
	if len(srv.cleanupLoad()) != 0 {
		t.Fatalf("bad entries were kept: %v", srv.cleanupLoad())
	}
	if !strings.Contains(logs.String(), "not a notebook prefix") {
		t.Fatalf("no WARN:\n%s", logs)
	}
}

func TestStoreCleanup_aDamagedListIsSetAsideNotOverwritten(t *testing.T) {
	srv, logs := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	if err := os.MkdirAll(srv.cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srv.cleanupPath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := srv.runStoreCleanup(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(srv.cleanupPath() + ".damaged"); err != nil {
		t.Fatalf("the damaged file was not kept: %v", err)
	}
	if !strings.Contains(logs.String(), "damaged") {
		t.Fatal("no WARN")
	}
}

func TestDeleteNotebook_aLocalFailureAfterTheCopyDropsTheArchive(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	nb, _ := srv.reg.Get("work")
	// a file where the archive directory belongs: the local archive step fails
	if err := os.WriteFile(filepath.Join(filepath.Dir(nb.Layout.Root()), ".archive"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := deleteNb(t, srv); rec.Code != http.StatusInternalServerError {
		t.Fatalf("want 500, got %d %s", rec.Code, rec.Body)
	}
	if got := keysWith(f.Keys(), "archived_notebooks"); len(got) != 0 {
		t.Fatalf("archive copies left: %v", got)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatal("original lost")
	}
	if _, ok := srv.reg.Get("work"); !ok {
		t.Fatal("the notebook is gone")
	}
	_ = logs
}

func TestRenameNotebook_anOriginalThatCannotBeCheckedIsKeptAndLoggedAsAnError(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodHead {
			return http.StatusInternalServerError
		}
		return 0
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if !strings.Contains(logs.String(), "could not be carried over") {
		t.Fatalf("no ERROR:\n%s", logs)
	}
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") || !hasKeySuffix(f.Keys(), "/play/vault/a.md") {
		t.Fatalf("an original was removed without a checked copy: %v", f.Keys())
	}
	if len(srv.cleanupLoad()) != 0 {
		t.Fatal("a prefix holding possibly the only copy must not be queued for cleanup")
	}
}

func TestRenameNotebook_aFailedListingAtTheEndIsLoggedAndQueued(t *testing.T) {
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	lists := 0
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2" {
			lists++
			if lists >= 3 { // the two listings of the copy pass; the one of Finish fails
				return http.StatusInternalServerError
			}
		}
		return 0
	}
	if code := renameNb(t, srv, "play"); code != http.StatusOK {
		t.Fatalf("rename: %d", code)
	}
	if !strings.Contains(logs.String(), "old objects remain") || len(srv.cleanupLoad()) != 1 {
		t.Fatalf("not queued: %v\n%s", srv.cleanupLoad(), logs)
	}
}

func TestDeleteNotebook_anArchiveNeverOverwritesAnEarlierOne(t *testing.T) {
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "a.md", "# a")
	mv, err := srv.startNotebookMove(t.Context(), "work", archivedPrefix("work", 5), true)
	if err != nil || mv == nil {
		t.Fatal(err)
	}
	_, err = srv.startNotebookMove(t.Context(), "work", archivedPrefix("work", 5), true)
	if !errors.Is(err, objstore.ErrTargetNotEmpty) {
		t.Fatalf("a second archive with the same name must be refused, got %v", err)
	}
	if len(keysWith(f.Keys(), "/archived_notebooks/work-5/")) != 1 {
		t.Fatalf("the first archive changed: %v", f.Keys())
	}
}

// putStoreObject writes one object under a notebook's prefix in the
// server's store, as another writer would.
func putStoreObject(t *testing.T, srv *Server, slug, rest, body string) {
	t.Helper()
	st, id, err := srv.remoteStore(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	key := id + "/" + slug + "/" + rest
	if err := st.Put(t.Context(), key, strings.NewReader(body), int64(len(body))); err != nil {
		t.Fatal(err)
	}
}
