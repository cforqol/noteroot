package httpapi

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
	"noteroot/internal/storecfg"
)

// Moving one notebook at a time (#360, ADR 0007): a per-notebook mode keyed by
// notebook id, a scope on the move, and a write pause for those notebooks only.

func putTo(t *testing.T, srv *Server, slug, path, body string) *http.Response {
	t.Helper()
	rr := httpDo(t, srv, http.MethodPut, "/n/"+slug+"/note?path="+path, body, nil)
	resp := rr.Result()
	if resp.StatusCode == http.StatusCreated { // a new note: the write worked
		resp.StatusCode = http.StatusOK
	}
	return resp
}

// addPlay registers a second notebook with one note on disk.
func addPlay(t *testing.T, srv *Server) *notebooks.Notebook {
	t.Helper()
	nb, err := srv.reg.Create("play", "Play")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nb.Layout.Vault(), "p.md"), []byte("# play"), 0o644); err != nil {
		t.Fatal(err)
	}
	return nb
}

// mixedEnv is a server with S3 configured, notes on disk and two notebooks.
func mixedEnv(t *testing.T) (*localEnv, *notebooks.Notebook) {
	t.Helper()
	e := newLocalEnv(t)
	return e, addPlay(t, e.srv)
}

func (e *localEnv) hasKeyPart(part string) bool {
	for _, k := range e.s3.Keys() {
		if strings.Contains(k, part) {
			return true
		}
	}
	return false
}

func TestStorageOf_resolvesTheNotebooksOwnModeThenTheDefault(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	nb, _ := srv.reg.Get("work")
	id := nb.Manifest.ID
	for _, tc := range []struct {
		name      string
		s3        bool
		notes     bool
		fresh     bool
		dataLocal bool
		books     map[string]string
		remote    bool
		any       bool
		attLocal  bool
	}{
		{name: "default is local", s3: true},
		{name: "env opt-in", s3: true, notes: true, remote: true, any: true},
		{name: "fresh install", s3: true, fresh: true, remote: true, any: true},
		{name: "own mode external", s3: true, books: map[string]string{id: "external"}, remote: true, any: true},
		{name: "own mode local beats the default", s3: true, notes: true, books: map[string]string{id: "local"}, any: true, attLocal: true},
		{name: "an entry no notebook has", s3: true, books: map[string]string{"other": "external"}},
		{name: "data local default", s3: true, dataLocal: true, attLocal: true},
		{name: "own external beats data local", s3: true, dataLocal: true, books: map[string]string{id: "external"}, remote: true, any: true},
		{name: "no store configured", s3: false, notes: true, books: map[string]string{id: "external"}},
	} {
		if !tc.s3 {
			srv.cfg.S3Endpoint = ""
		}
		srv.cfg.S3Notes, srv.cfg.DataLocal, srv.cfg.Books = tc.notes, tc.dataLocal, tc.books
		srv.notesFresh.Store(tc.fresh)
		if got := srv.noteRemoteFor(nb); got != tc.remote {
			t.Errorf("%s: noteRemoteFor=%v", tc.name, got)
		}
		if got := srv.noteRemoteEnabled(); got != tc.any {
			t.Errorf("%s: noteRemoteEnabled=%v", tc.name, got)
		}
		if got := srv.attachmentsLocal(nb); got != tc.attLocal {
			t.Errorf("%s: attachmentsLocal=%v", tc.name, got)
		}
		if got := srv.noteRemoteSlug("work"); got != tc.remote {
			t.Errorf("%s: noteRemoteSlug=%v", tc.name, got)
		}
	}
	if srv.noteRemoteSlug("ghost") {
		t.Error("an unknown notebook has no storage")
	}
}

func TestStorageOf_aRenameKeepsTheModeBecauseItFollowsTheId(t *testing.T) {
	e, _ := mixedEnv(t)
	work, _ := e.srv.reg.Get("work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	renamed, err := e.srv.reg.Rename("work", "work2")
	if err != nil {
		t.Fatal(err)
	}
	if !e.srv.noteRemoteFor(renamed) || !e.srv.noteRemoteSlug("work2") {
		t.Fatal("the mode did not follow the id")
	}
}

func TestEffectiveStorage_isMixedWhenTheNotebooksDisagree(t *testing.T) {
	e, play := mixedEnv(t)
	work, _ := e.srv.reg.Get("work")
	if eff, books := e.srv.effectiveStorage(); eff != "local" || len(books) != 2 {
		t.Fatalf("%s %v", eff, books)
	}
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	eff, books := e.srv.effectiveStorage()
	if eff != "mixed" || books[0] != (bookStorage{"play", "local"}) || books[1] != (bookStorage{"work", "external"}) {
		t.Fatalf("%s %v", eff, books)
	}
	e.srv.cfg.Books[play.Manifest.ID] = "external"
	if eff, _ := e.srv.effectiveStorage(); eff != "external" {
		t.Fatalf("%s", eff)
	}
	// no notebook: the default answers
	empty := newTestServer(t, config.AuthNone, nil)
	empty.cfg.S3Endpoint, empty.cfg.S3Bucket, empty.cfg.S3Region, empty.cfg.S3AccessKey, empty.cfg.S3SecretKey = "http://x", "b", "r", "a", "s"
	if eff, _ := empty.effectiveStorage(); eff != "local" {
		t.Fatalf("%s", eff)
	}
	empty.cfg.S3Notes = true
	if eff, _ := empty.effectiveStorage(); eff != "external" {
		t.Fatalf("%s", eff)
	}
}

func TestMixedMode_eachNotebookReadsAndWritesWhereItLives(t *testing.T) {
	e, _ := mixedEnv(t)
	work, _ := e.srv.reg.Get("work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}

	if resp := putTo(t, e.srv, "work", "n1.md", "# in the store"); resp.StatusCode != http.StatusOK {
		t.Fatalf("work: %d", resp.StatusCode)
	}
	if resp := putTo(t, e.srv, "play", "n2.md", "# on disk"); resp.StatusCode != http.StatusOK {
		t.Fatalf("play: %d", resp.StatusCode)
	}
	if !e.hasKeyPart("/work/vault/n1.md") {
		t.Fatalf("the external notebook's note is not in the store: %v", e.s3.Keys())
	}
	if e.hasKeyPart("/play/") || e.hasKeyPart("n2.md") {
		t.Fatalf("the local notebook reached the store: %v", e.s3.Keys())
	}
	if got := readFile(t, filepath.Join(mustNb(t, e.srv, "play").Layout.Vault(), "n2.md")); !strings.HasSuffix(got, "# on disk") {
		t.Fatalf("%q", got)
	}
	if rr := get(t, e.srv, "/n/play/note?path=n2.md", nil); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "on disk") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if rr := get(t, e.srv, "/n/work/note?path=n1.md", nil); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "in the store") {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	// reconcile only exists for the notebook that lives in the store
	if rr := httpDo(t, e.srv, http.MethodPost, "/n/play/storage/reconcile", "", nil); rr.Code != http.StatusConflict {
		t.Fatalf("reconcile of a local notebook: %d", rr.Code)
	}
	// the mode route tells each notebook's answer
	code, resp := e.get(t, modePath)
	if code != http.StatusOK || resp["effective"] != "mixed" {
		t.Fatalf("%d %v", code, resp)
	}
	list := resp["notebooks"].([]any)
	if len(list) != 2 || list[0].(map[string]any)["slug"] != "play" || list[0].(map[string]any)["storage"] != "local" ||
		list[1].(map[string]any)["storage"] != "external" {
		t.Fatalf("%v", list)
	}
	// a rename of the local notebook makes no store call, the other's carries its objects
	if got := e.externalNames(); len(got) != 1 || got[0].Slug != "work" {
		t.Fatalf("%v", got)
	}
}

func (e *localEnv) externalNames() []bookStorage {
	var out []bookStorage
	_, books := e.srv.effectiveStorage()
	for _, b := range books {
		if b.Storage == "external" {
			out = append(out, b)
		}
	}
	return out
}

func mustNb(t *testing.T, srv *Server, slug string) *notebooks.Notebook {
	t.Helper()
	nb, ok := srv.reg.Get(slug)
	if !ok {
		t.Fatalf("no notebook %s", slug)
	}
	return nb
}

func TestCleanup_touchesOnlyTheNotebooksThatLiveInTheStore(t *testing.T) {
	e, _ := mixedEnv(t)
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	got := e.srv.externalBooks()
	if len(got) != 1 || got[0].Slug != "work" {
		t.Fatalf("%+v", got)
	}
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "local"}
	if got := e.srv.externalBooks(); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestGitShip_followsEachNotebooksOwnStorage(t *testing.T) {
	e, _ := mixedEnv(t)
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	if !e.srv.gitShipFor("work") || e.srv.gitShipFor("play") || e.srv.gitShipFor("ghost") {
		t.Fatal("gitShipFor")
	}
	if !e.srv.gitShipWanted("work") || e.srv.gitShipWanted("play") || !e.srv.gitShipWanted("ghost") {
		t.Fatal("gitShipWanted: a gone notebook is forgotten, a local one is not shipped")
	}
	e.srv.cfg.Books = nil
	if e.srv.gitShipWanted("ghost") {
		t.Fatal("no notebook ships")
	}
}

func TestNotebookOfWrite_andScopedOut(t *testing.T) {
	for path, want := range map[string]string{
		"/n/work/note":                   "work",
		"/api/v1/n/work/resources":       "work",
		"/hooks/work/inbox":              "work",
		"/api/v1/notebooks/work":         "work",
		"/api/v1/notebooks/work/archive": "work",
		"/api/v1/notebooks":              "",
		"/api/v1/notebooks/":             "",
		"/api/v1/user/sidebar":           "",
		"/n/":                            "",
	} {
		if got, ok := notebookOfWrite(path); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v", path, got, ok)
		}
	}
	whole := storecfg.Migration{}
	scoped := storecfg.Migration{Books: []string{"work"}}
	for _, tc := range []struct {
		m    storecfg.Migration
		path string
		out  bool
	}{
		{whole, "/n/work/note", false},
		{whole, "/api/v1/user/sidebar", false},
		{scoped, "/n/work/note", false},
		{scoped, "/api/v1/notebooks/work", false},
		{scoped, "/n/play/note", true},
		{scoped, "/api/v1/notebooks/play", true},
		{scoped, "/api/v1/notebooks", true},
		{scoped, "/api/v1/user/sidebar", true},
	} {
		if got := scopedOut(tc.m, tc.path); got != tc.out {
			t.Errorf("%v %s: out=%v", tc.m.Books, tc.path, got)
		}
	}
}

func TestSameBooks(t *testing.T) {
	for _, tc := range []struct {
		have, want []string
		same       bool
	}{
		{nil, nil, true}, {[]string{"a"}, nil, true}, {nil, []string{"a"}, false},
		{[]string{"a", "b"}, []string{"b", "a", "a"}, true}, {[]string{"a"}, []string{"b"}, false},
	} {
		if got := sameBooks(tc.have, tc.want); got != tc.same {
			t.Errorf("%v %v: %v", tc.have, tc.want, got)
		}
	}
}

func TestToExternal_scopeValidationAndPlansPerSelectedNotebook(t *testing.T) {
	e, _ := mixedEnv(t)
	code, resp := e.post(t, toExtPlan, `{}`)
	if code != http.StatusOK || resp["whole"] != true || len(resp["notebooks"].([]any)) != 2 {
		t.Fatalf("all: %d %v", code, resp)
	}
	code, resp = e.post(t, toExtPlan, `{"notebooks":["work","play","work"]}`)
	if code != http.StatusOK || resp["whole"] != true {
		t.Fatalf("every notebook is the whole move: %d %v", code, resp)
	}
	code, resp = e.post(t, toExtPlan, `{"notebooks":["play"]}`)
	books, _ := resp["notebooks"].([]any)
	if code != http.StatusOK || resp["whole"] != false || len(books) != 1 || books[0].(map[string]any)["slug"] != "play" ||
		books[0].(map[string]any)["objects"] != float64(1) || resp["objects"] != float64(1) || resp["bytes"] != float64(6) {
		t.Fatalf("one notebook: %d %v", code, resp)
	}
	code, resp = e.post(t, toExtPlan, `{"notebooks":["play","nope","nada"]}`)
	if code != http.StatusNotFound || resp["code"] != "no_such_notebook" || len(resp["slugs"].([]any)) != 2 {
		t.Fatalf("unknown: %d %v", code, resp)
	}
	// a notebook already in the store cannot be moved there again
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	code, resp = e.post(t, toExtPlan, `{"notebooks":["work"]}`)
	if code != http.StatusConflict || resp["code"] != "already_external" || resp["slugs"].([]any)[0] != "work" {
		t.Fatalf("already: %d %v", code, resp)
	}
	// no names: what is left, scoped because a notebook has a mode of its own
	code, resp = e.post(t, toExtPlan, `{}`)
	books, _ = resp["notebooks"].([]any)
	if code != http.StatusOK || resp["whole"] != false || len(books) != 1 || books[0].(map[string]any)["slug"] != "play" {
		t.Fatalf("rest: %d %v", code, resp)
	}
	e.srv.cfg.Books[mustNb(t, e.srv, "play").Manifest.ID] = "external"
	if code, resp = e.post(t, toExtPlan, `{}`); code != http.StatusConflict || resp["code"] != "already_external" {
		t.Fatalf("nothing left: %d %v", code, resp)
	}
}

func TestToExternal_aServerWithoutNotebooksFollowsTheDefault(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, nil)
	if sc, f := srv.resolveScope(nil, true); f != nil || sc.only != nil || len(sc.slugs) != 0 {
		t.Fatalf("%+v %v", sc, f)
	}
	if _, f := srv.resolveScope(nil, false); f == nil || f.body["code"] != codeNotExternal {
		t.Fatalf("%v", f)
	}
	srv.cfg.S3Endpoint, srv.cfg.S3Bucket, srv.cfg.S3Region, srv.cfg.S3AccessKey, srv.cfg.S3SecretKey = "http://x", "b", "r", "a", "s"
	srv.cfg.S3Notes = true
	if _, f := srv.resolveScope(nil, true); f == nil || f.body["code"] != "already_external" {
		t.Fatalf("%v", f)
	}
	if sc, f := srv.resolveScope(nil, false); f != nil || sc.only != nil {
		t.Fatalf("%+v %v", sc, f)
	}
}

func TestConversionRefusal_onlyLooksAtTheNotebooksOfTheMove(t *testing.T) {
	e, _ := mixedEnv(t)
	play := mustNb(t, e.srv, "play")
	play.Manifest.Encryption = &notebooks.Encryption{Pending: "encrypt"}
	if f := e.srv.conversionRefusal(nil); f == nil || f.body["reason"] != "conversion_pending" {
		t.Fatalf("%v", f)
	}
	if f := e.srv.conversionRefusal([]string{"work"}); f != nil {
		t.Fatalf("an unrelated notebook must not stop the move: %v", f)
	}
	if f := e.srv.conversionRefusal([]string{"play"}); f == nil {
		t.Fatal("its own conversion stops it")
	}
}

// blockAt makes the run stop at the n-th verified object until release.
func blockAt(t *testing.T, e *localEnv, n int64) (reached <-chan struct{}, release func()) {
	hold, ch := make(chan struct{}), make(chan struct{})
	var once, rel sync.Once
	release = func() { rel.Do(func() { close(hold) }) }
	t.Cleanup(release) // a failed test must not leave the run waiting; runs before the idle wait
	e.srv.migr.hook = func(v int64) error {
		if v == n {
			once.Do(func() { close(ch) })
			<-hold
		}
		return nil
	}
	return ch, release
}

func TestToExternal_oneNotebookMovesWhileTheOtherStaysWritable(t *testing.T) {
	e, _ := mixedEnv(t)
	t.Cleanup(e.idle)
	reached, release := blockAt(t, e, 2)
	code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["work"]}`)
	if code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	if rec := e.record(t); len(rec.Books) != 1 || rec.Books[0] != "work" || rec.Kind != storecfg.KindToExternal {
		t.Fatalf("record %+v", rec)
	}
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy never started")
	}
	// the other notebook is fully writable; the moving one is not
	if resp := putTo(t, e.srv, "play", "during.md", "# during"); resp.StatusCode != http.StatusOK {
		t.Fatalf("play during: %d", resp.StatusCode)
	}
	if rr := putNoteReq(t, e.srv, "during.md", "# x"); rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrating) ||
		!strings.Contains(rr.Body.String(), `"notebooks":["work"]`) {
		t.Fatalf("work during: %d %s", rr.Code, rr.Body)
	}
	for _, rq := range []struct{ method, url, body string }{
		{http.MethodPatch, "/api/v1/notebooks/work", `{"slug":"renamed"}`},
		{http.MethodDelete, "/api/v1/notebooks/work", ""},
		{http.MethodPost, "/n/work/resources/stats", ""},
		{http.MethodPut, "/api/v1/n/work/note?path=a.md", "x"},
	} {
		if rr := httpDo(t, e.srv, rq.method, rq.url, rq.body, nil); rr.Code != http.StatusLocked {
			t.Errorf("%s %s of the moving notebook: %d", rq.method, rq.url, rr.Code)
		}
	}
	for _, rq := range []struct{ method, url, body string }{
		{http.MethodPatch, "/api/v1/notebooks/play", `{"slug":"play"}`},
		{http.MethodPost, "/api/v1/notebooks", `{"slug":"third","name":"Third"}`},
		{http.MethodPut, "/api/v1/user/sidebar", `{}`},
	} {
		if rr := httpDo(t, e.srv, rq.method, rq.url, rq.body, map[string]string{"Content-Type": "application/json"}); rr.Code == http.StatusLocked {
			t.Errorf("%s %s of the other notebook: locked", rq.method, rq.url)
		}
	}
	if rr := get(t, e.srv, "/n/work/note?path=index.md", nil); rr.Code != http.StatusOK {
		t.Fatalf("reads stay open: %d", rr.Code)
	}
	release()
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Verified != 6 {
		t.Fatalf("only the notebook's six objects: %+v", m)
	}
	if e.hasKeyPart("/play/") {
		t.Fatalf("the other notebook was copied: %v", e.s3.Keys())
	}
	// done, not yet restarted: still the moving notebook alone is paused, with the restart code
	if rr := putNoteReq(t, e.srv, "after.md", "# x"); rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrationDone) {
		t.Fatalf("after: %d %s", rr.Code, rr.Body)
	}
	if resp := putTo(t, e.srv, "play", "after.md", "# after"); resp.StatusCode != http.StatusOK {
		t.Fatalf("play after: %d", resp.StatusCode)
	}
	p, ok, err := storecfg.ReadPending(e.srv.cfg.DataDir)
	work := mustNb(t, e.srv, "work")
	if err != nil || !ok || p.Notes != "" || len(p.Books) != 1 || p.Books[work.Manifest.ID] != storecfg.ModeExternal {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
	// the restart: the switch applies to the one notebook
	e.restartBooks(t)
	if !e.srv.noteRemoteFor(work) || e.srv.noteRemoteFor(mustNb(t, e.srv, "play")) {
		t.Fatal("after the restart work is in the store and play on disk")
	}
	if resp := putTo(t, e.srv, "work", "n1.md", "# new"); resp.StatusCode != http.StatusOK || !e.hasKeyPart("/work/vault/n1.md") {
		t.Fatalf("work after the restart: %d %v", resp.StatusCode, e.s3.Keys())
	}
	if code, resp := e.get(t, modePath); code != http.StatusOK || resp["effective"] != "mixed" {
		t.Fatalf("%d %v", code, resp)
	}
	if mode, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir); mode.Mode != "" || mode.CleanupOffer == nil {
		t.Fatalf("%+v", mode)
	}
	// only the notebook in the store may be cleaned up
	if got := e.srv.externalBooks(); len(got) != 1 || got[0].Slug != "work" {
		t.Fatalf("%+v", got)
	}
}

// restartBooks plays the next start for a per-notebook switch.
func (e *localEnv) restartBooks(t *testing.T) {
	t.Helper()
	e.srv.stopMigration()
	ok, err := storecfg.Apply(e.srv.cfg.DataDir, objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storeIDFile)).Save)
	if err != nil || !ok {
		t.Fatalf("apply %v %v", ok, err)
	}
	mode, _, err := storecfg.ReadMode(e.srv.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	e.srv.cfg.Books = mode.Books
	e.srv.migr.active.Store(false)
	e.srv.migr.m = storecfg.Migration{}
}

func TestToExternal_aKilledScopedRunResumesAtItsCursorAndKeepsItsScope(t *testing.T) {
	e, _ := mixedEnv(t)
	killed := make(chan struct{})
	e.srv.migr.hook = func(n int64) error {
		if n == 3 {
			close(killed)
			return context.Canceled // the process dies after the third object
		}
		return nil
	}
	if code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["work"]}`); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("never reached the third object")
	}
	e.srv.stopMigration()
	rec := e.record(t)
	if rec.State != storecfg.MigrationRunning || rec.Verified != 3 || len(rec.Books) != 1 || rec.Books[0] != "work" {
		t.Fatalf("record %+v", rec)
	}
	// the next start: the guard is scoped again before the run is back
	e.srv.migr.hook = nil
	e.srv.initMigration()
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Verified != 6 || len(m.Books) != 1 {
		t.Fatalf("%+v", m)
	}
	if e.hasKeyPart("/play/") {
		t.Fatalf("play was copied: %v", e.s3.Keys())
	}
	if resp := putTo(t, e.srv, "play", "after.md", "# after"); resp.StatusCode != http.StatusOK {
		t.Fatalf("play stays writable: %d", resp.StatusCode)
	}
}

func TestToExternal_aSecondNotebookJoinsTheStoreOfTheFirst(t *testing.T) {
	e, _ := mixedEnv(t)
	if code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["work"]}`); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	e.wait(t, storecfg.MigrationComplete)
	e.restartBooks(t)
	e.srv.cfg.Books = mustMode(t, e.srv).Books
	// the same store again, now for the other notebook: its marker is this server's
	code, resp := e.post(t, toExtPlan, `{}`)
	if code != http.StatusOK || resp["reusesStore"] != true || resp["whole"] != false {
		t.Fatalf("%d %v", code, resp)
	}
	if code, resp = e.post(t, toExtStart, `{"confirm":true}`); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	e.wait(t, storecfg.MigrationComplete)
	e.restartBooks(t)
	if !e.srv.noteRemoteFor(mustNb(t, e.srv, "play")) || !e.srv.noteRemoteFor(mustNb(t, e.srv, "work")) {
		t.Fatalf("books %v", e.srv.cfg.Books)
	}
	if !e.hasKeyPart("/play/vault/p.md") || !e.hasKeyPart("/work/vault/index.md") {
		t.Fatalf("%v", e.s3.Keys())
	}
}

func mustMode(t *testing.T, srv *Server) storecfg.Mode {
	t.Helper()
	m, _, err := storecfg.ReadMode(srv.cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestToExternal_aFailedScopedRunResumesOnlyForItsOwnNotebooks(t *testing.T) {
	e, _ := mixedEnv(t)
	e.srv.migr.hook = func(n int64) error {
		if n == 2 {
			return os.ErrClosed // a failure that is not a cancel: the run is recorded as failed
		}
		return nil
	}
	if code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["work"]}`); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	e.wait(t, storecfg.MigrationFailed)
	e.srv.migr.hook = nil
	// another notebook's request does not hijack the record
	if code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["play"]}`); code != http.StatusConflict || resp["code"] != "migration_exists" {
		t.Fatalf("%d %v", code, resp)
	}
	code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["work"]}`)
	if code != http.StatusAccepted || resp["resumed"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
}

func TestToExternal_aStartNamingAnUnknownNotebookRecordsNothing(t *testing.T) {
	e, _ := mixedEnv(t)
	if code, resp := e.post(t, toExtStart, `{"confirm":true,"notebooks":["nope"]}`); code != http.StatusNotFound || resp["code"] != "no_such_notebook" {
		t.Fatalf("%d %v", code, resp)
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("a record was made")
	}
}

// backMixed is a server where both notebooks live in the store (the default
// of the environment) and the store is seeded for "work" only.
func backMixed(t *testing.T) *backEnv {
	t.Helper()
	e := newBackEnv(t)
	addPlay(t, e.srv)
	return e
}

func TestToLocal_oneNotebookComesBackWhileTheOtherStaysInTheStore(t *testing.T) {
	e := backMixed(t)
	code, resp := e.post(t, toLocPlan, `{"notebooks":["work"]}`)
	if code != http.StatusOK || resp["whole"] != false || resp["objects"] != float64(9) || len(resp["notebooks"].([]any)) != 1 || resp["notebooks"].([]any)[0].(map[string]any)["objects"] != float64(9) {
		t.Fatalf("plan %d %v", code, resp)
	}
	if code, resp = e.post(t, toLocPlan, `{"notebooks":["nope"]}`); code != http.StatusNotFound || resp["code"] != "no_such_notebook" {
		t.Fatalf("unknown %d %v", code, resp)
	}
	if code, resp = e.post(t, toLocStart, `{"confirm":true,"replace":true,"notebooks":["work"]}`); code != http.StatusAccepted {
		t.Fatalf("start %d %v", code, resp)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if len(m.Books) != 1 || m.Verified != 9 {
		t.Fatalf("%+v", m)
	}
	p, ok, err := storecfg.ReadPending(e.srv.cfg.DataDir)
	work := mustNb(t, e.srv, "work")
	if err != nil || !ok || p.Notes != "" || p.Books[work.Manifest.ID] != storecfg.ModeLocal || p.Choice != storecfg.ChoiceToLocal {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
	// the other notebook kept writing while it ran
	if resp := putTo(t, e.srv, "play", "x.md", "# x"); resp.StatusCode == http.StatusLocked {
		t.Fatal("the other notebook was locked")
	}
	e.restartBooks(t)
	if e.srv.noteRemoteFor(work) || !e.srv.noteRemoteFor(mustNb(t, e.srv, "play")) {
		t.Fatal("work is on disk, play stays in the store")
	}
	if !e.srv.attachmentsLocal(work) || e.srv.attachmentsLocal(mustNb(t, e.srv, "play")) {
		t.Fatal("attachments follow the notebook")
	}
	before := e.writes.Load()
	if resp := putTo(t, e.srv, "work", "after-back.md", "# local now"); resp.StatusCode != http.StatusOK {
		t.Fatalf("%d", resp.StatusCode)
	}
	if e.writes.Load() != before {
		t.Fatal("the notebook that came back wrote to the store")
	}
	if got := readFile(t, filepath.Join(work.Layout.Vault(), "after-back.md")); !strings.HasSuffix(got, "# local now") {
		t.Fatalf("%q", got)
	}
	if e.hasKeyPart("after-back.md") {
		t.Fatal("in the store")
	}
}

func TestToLocal_aNotebookAlreadyOnDiskIsRefusedByName(t *testing.T) {
	e := backMixed(t)
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "local"}
	code, resp := e.post(t, toLocPlan, `{"notebooks":["work"]}`)
	if code != http.StatusConflict || resp["code"] != codeNotExternal || resp["slugs"].([]any)[0] != "work" {
		t.Fatalf("%d %v", code, resp)
	}
}

func TestToLocal_aKilledScopedRunResumesWithItsScope(t *testing.T) {
	e := backMixed(t)
	killed := make(chan struct{})
	e.srv.migr.hook = func(n int64) error {
		if n == 3 {
			close(killed)
			return context.Canceled
		}
		return nil
	}
	if code, resp := e.post(t, toLocStart, `{"confirm":true,"replace":true,"notebooks":["work"]}`); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("never reached the third object")
	}
	e.srv.stopMigration()
	if rec := e.record(t); rec.State != storecfg.MigrationRunning || len(rec.Books) != 1 || rec.Verified != 3 {
		t.Fatalf("%+v", rec)
	}
	e.srv.migr.hook = nil
	e.srv.initMigration()
	t.Cleanup(e.idle)
	if m := e.wait(t, storecfg.MigrationComplete); m.Verified != 9 {
		t.Fatalf("%+v", m)
	}
	if n := e.writes.Load(); n != 0 {
		t.Fatalf("the store was written %d times", n)
	}
}

func TestHydrateAndReconcile_skipTheNotebooksOnDisk(t *testing.T) {
	e, _ := mixedEnv(t)
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "external"}
	e.srv.hydrateCold(context.Background())
	e.srv.reconcileStore(context.Background())
	e.srv.warnVisibleKeys()
	play := mustNb(t, e.srv, "play")
	for _, marker := range []string{"cache-vault.done", "cache-trash.done"} {
		if _, err := os.Stat(filepath.Join(play.Layout.App(), marker)); err == nil {
			t.Errorf("the notebook on disk was filled from the store (%s)", marker)
		}
	}
	if e.hasKeyPart("/play/") {
		t.Fatalf("%v", e.s3.Keys())
	}
}

func TestBookIDs_mapsSlugsToIdsAndRefusesAGoneNotebook(t *testing.T) {
	e, play := mixedEnv(t)
	got, err := e.srv.bookIDs([]string{"play", "work"})
	if err != nil || got["play"] != play.Manifest.ID || got["work"] != mustNb(t, e.srv, "work").Manifest.ID {
		t.Fatalf("%v %v", got, err)
	}
	if _, err := e.srv.bookIDs([]string{"ghost"}); err == nil {
		t.Fatal("a notebook that is gone has no id")
	}
}
