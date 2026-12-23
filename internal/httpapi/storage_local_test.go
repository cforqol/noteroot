package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/notebooks"
	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/storecfg"
)

// The move of the notes from this server's disks to the object store (#358):
// the configured location is the destination, the notebooks are the source.

const (
	toExtPlan    = "/api/v1/storage/to-external/plan"
	toExtStart   = "/api/v1/storage/to-external/start"
	toExtDecline = "/api/v1/storage/to-external/decline"
	modePath     = "/api/v1/storage/mode"
)

type localEnv struct {
	srv  *Server
	s3   *objstoretest.FakeS3
	nb   *notebooks.Notebook
	logs interface{ String() string }
	sha  string
}

// newLocalEnv is a server whose S3 is configured (attachments, backups) but
// whose notes live on disk: a note, a note in a folder, a trashed note with
// its record and one attachment.
func newLocalEnv(t *testing.T) *localEnv {
	t.Helper()
	srv, logs := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.DataDir = t.TempDir()
	srv.migr.sleep = func(context.Context, time.Duration) error { return nil }
	nb, _ := srv.reg.Get("work")
	put := func(p, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put(filepath.Join(nb.Layout.Vault(), "sub dir", "my note é.md"), "# b")
	put(filepath.Join(nb.Layout.Trash(), "old.md"), "# old")
	put(filepath.Join(nb.Layout.Trash(), "old.md.json"), `{"name":"old.md"}`)
	sum := sha256.Sum256([]byte("picture"))
	sha := hex.EncodeToString(sum[:])
	put(filepath.Join(nb.Layout.Resources(), sha[:2], sha), "picture")
	return &localEnv{srv: srv, s3: f, nb: nb, logs: logs, sha: sha}
}

func (e *localEnv) post(t *testing.T, path, body string) (int, map[string]any) {
	t.Helper()
	rr := httpDo(t, e.srv, http.MethodPost, path, body, map[string]string{"Content-Type": "application/json"})
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (e *localEnv) get(t *testing.T, path string) (int, map[string]any) {
	t.Helper()
	rr := httpDo(t, e.srv, http.MethodGet, path, "", nil)
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func (e *localEnv) start(t *testing.T) (int, map[string]any) {
	t.Helper()
	return e.post(t, toExtStart, `{"confirm":true}`)
}

func (e *localEnv) wait(t *testing.T, state string) storecfg.Migration {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if m, _ := e.srv.migrationSnapshot(); m.State == state {
			return m
		}
		time.Sleep(10 * time.Millisecond)
	}
	m, _ := e.srv.migrationSnapshot()
	t.Fatalf("migration state %q, want %q (reason %q)", m.State, state, m.Reason)
	return m
}

// idle waits until the background run is not running any more.
func (e *localEnv) idle() {
	e.srv.stopMigration()
}

func (e *localEnv) object(t *testing.T, key string) string {
	t.Helper()
	b, ok := e.s3.Object(key)
	if !ok {
		t.Fatalf("missing object %s in %v", key, e.s3.Keys())
	}
	return string(b)
}

func (e *localEnv) record(t *testing.T) storecfg.Migration {
	t.Helper()
	m, ok, err := storecfg.ReadMigration(e.srv.cfg.DataDir)
	if err != nil || !ok {
		t.Fatalf("no record: %v %v", ok, err)
	}
	return m
}

func TestToExternal_planCountsWhatWouldMoveAndWritesNothing(t *testing.T) {
	e := newLocalEnv(t)
	code, resp := e.post(t, toExtPlan, `{}`)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, resp)
	}
	// index.md, note.md, "sub dir/my note é.md", trash note and record, one attachment
	if resp["objects"] != float64(6) || resp["bytes"] != float64(len("# Test SECRET-TITLE")+3+5+len(`{"name":"old.md"}`)+7+7) {
		t.Fatalf("%v", resp)
	}
	if resp["estimateSeconds"].(float64) < 1 || resp["reusesStore"] != false {
		t.Fatalf("%v", resp)
	}
	books := resp["notebooks"].([]any)
	if len(books) != 1 || books[0].(map[string]any)["slug"] != "work" || books[0].(map[string]any)["objects"] != float64(6) {
		t.Fatalf("%v", books)
	}
	if n := len(e.s3.Keys()); n != 0 {
		t.Fatalf("a plan wrote %v", e.s3.Keys())
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("a plan recorded a migration")
	}
}

func TestToExternal_startCopiesVerifiesAndQueuesTheSwitchWithoutTouchingTheSource(t *testing.T) {
	e := newLocalEnv(t)
	before := dirDigest(t, e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources())
	code, resp := e.start(t)
	if code != http.StatusAccepted || resp["migrating"] != true || resp["plan"] == nil {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Kind != storecfg.KindToExternal || m.Verified != 6 || m.SrcID == m.DstID {
		t.Fatalf("%+v", m)
	}
	p, ok, err := storecfg.ReadPending(e.srv.cfg.DataDir)
	if err != nil || !ok || p.Choice != storecfg.ChoiceMigrate || p.Notes != storecfg.ModeExternal || p.StoreID != m.DstID {
		t.Fatalf("pending %+v %v %v", p, ok, err)
	}
	// read back through the destination, key by key
	if got := e.object(t, m.DstID+"/work/vault/index.md"); got != "# Test SECRET-TITLE" {
		t.Fatalf("note %q", got)
	}
	if got := e.object(t, m.DstID+"/work/vault/sub%20dir/my%20note%20%C3%A9.md"); got != "# b" {
		t.Fatalf("folder note %q", got)
	}
	if got := e.object(t, m.DstID+"/work/trash/old.md"); got != "# old" {
		t.Fatalf("trash %q", got)
	}
	e.object(t, m.DstID+"/work/trash/old.md.json")
	if got := e.object(t, e.sha); got != "picture" {
		t.Fatalf("attachment %q", got)
	}
	if mk, err := objstore.ReadMarker(context.Background(), e.srv.offsiteTestStore(t)); err != nil || mk.StoreID != m.DstID {
		t.Fatalf("marker %+v %v", mk, err)
	}
	if after := dirDigest(t, e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources()); after != before {
		t.Fatal("the source changed")
	}
	if rr := httpDo(t, e.srv, http.MethodGet, changePath, "", nil); !strings.Contains(rr.Body.String(), `"kind":"to_external"`) {
		t.Fatalf("progress: %s", rr.Body)
	}
	if strings.Contains(e.logs.String(), offsiteSecret) || strings.Contains(e.logs.String(), "SECRET-TITLE") {
		t.Fatal("a secret or a note title is in the logs")
	}
}

// dirDigest is a cheap fingerprint of directories: names, sizes and bytes.
func dirDigest(t *testing.T, dirs ...string) string {
	t.Helper()
	h := sha256.New()
	for _, d := range dirs {
		_ = filepath.WalkDir(d, func(p string, de os.DirEntry, err error) error {
			if err != nil || de.IsDir() {
				return nil
			}
			b, _ := os.ReadFile(p)
			h.Write([]byte(p))
			h.Write(b)
			return nil
		})
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestToExternal_theLocationThatAlreadyHoldsThisServersStoreKeepsItsId(t *testing.T) {
	e := newLocalEnv(t)
	if err := objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storecfg.StoreIDFile)).Save(oldStoreID); err != nil {
		t.Fatal(err)
	}
	putChangeObj(t, e.s3, objstore.MarkerKey, `{"store_id":"`+oldStoreID+`","format_version":1}`)
	putChangeObj(t, e.s3, oldStoreID+"/work/vault/other.md", "already there")
	code, resp := e.post(t, toExtPlan, `{}`)
	if code != http.StatusOK || resp["reusesStore"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	if code, resp := e.start(t); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.DstID != oldStoreID {
		t.Fatalf("dst %s", m.DstID)
	}
	if got := e.object(t, oldStoreID+"/work/vault/index.md"); got != "# Test SECRET-TITLE" {
		t.Fatalf("%q", got)
	}
	e.object(t, oldStoreID+"/work/vault/other.md") // what the store held stays
}

func TestToExternal_aLocationOfAnotherStoreOrUnknownDataIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ key, body, reason string }{
		"another store": {objstore.MarkerKey, `{"store_id":"` + newStoreID + `","format_version":1}`, "location_other"},
		"data":          {"stray/file", "x", "location_data"},
		"corrupt":       {objstore.MarkerKey, `{`, "location_corrupt"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newLocalEnv(t)
			putChangeObj(t, e.s3, tc.key, tc.body)
			for _, path := range []string{toExtPlan, toExtStart} {
				code, resp := e.post(t, path, `{"confirm":true}`)
				if code != http.StatusConflict || resp["code"] != codeToExternalUnavailable || resp["reason"] != tc.reason {
					t.Fatalf("%s: %d %v", path, code, resp)
				}
			}
			if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
				t.Fatal("a refused start was recorded")
			}
		})
	}
}

func TestToExternal_refusalsBeforeAnythingIsRecorded(t *testing.T) {
	type tc struct {
		prep         func(e *localEnv)
		status       int
		code, reason string
	}
	cases := map[string]tc{
		"not configured":   {func(e *localEnv) { e.srv.cfg.S3Endpoint = "" }, 409, "storage_not_configured", ""},
		"already external": {func(e *localEnv) { e.srv.cfg.S3Notes = true }, 409, "already_external", ""},
		"change queued": {func(e *localEnv) {
			if err := storecfg.WritePending(e.srv.cfg.DataDir, storecfg.Pending{Location: e.srv.currentTestLocation(), StoreID: newStoreID, Choice: storecfg.ChoiceStartFresh}); err != nil {
				panic(err)
			}
		}, 409, "change_pending", ""},
		"conversion pending": {func(e *localEnv) {
			e.nb.Manifest.Encryption = &notebooks.Encryption{Enabled: true, Pending: notebooks.PendingEncrypt}
		}, 409, codeToExternalUnavailable, "conversion_pending"},
		"conversion running": {func(e *localEnv) {
			e.srv.enc.mu.Lock()
			e.srv.enc.jobs = map[string]*encJob{"work": {State: jobRunning}}
			e.srv.enc.mu.Unlock()
		}, 409, codeToExternalUnavailable, "conversion_running"},
		"unreachable": {func(e *localEnv) {
			e.s3.Inject = func(*http.Request) int { return 503 }
		}, 503, codeToExternalUnavailable, "unavailable"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLocalEnv(t)
			c.prep(e)
			for _, path := range []string{toExtPlan, toExtStart} {
				code, resp := e.post(t, path, `{"confirm":true}`)
				if code != c.status || resp["code"] != c.code || (c.reason != "" && resp["reason"] != c.reason) {
					t.Fatalf("%s: %d %v", path, code, resp)
				}
			}
			if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
				t.Fatal("a refused start was recorded")
			}
		})
	}
}

func (s *Server) currentTestLocation() storecfg.Location {
	return storecfg.Location{Endpoint: s.cfg.S3Endpoint, Bucket: s.cfg.S3Bucket, Region: s.cfg.S3Region, PathStyle: s.cfg.S3PathStyle}
}

func TestToExternal_twoNotebooksHoldingOneShaInTwoSizesAreRefused(t *testing.T) {
	e := newLocalEnv(t)
	other := filepath.Join(filepath.Dir(filepath.Dir(e.nb.Layout.Vault())), "other")
	writeTestManifest(t, other, "other")
	reg, problems := notebooks.Open(filepath.Dir(filepath.Dir(other)))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	e.srv.reg = reg
	ob, _ := reg.Get("other")
	p := filepath.Join(ob.Layout.Resources(), e.sha[:2], e.sha)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("a different size"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, resp := e.post(t, toExtPlan, `{}`)
	if code != http.StatusConflict || resp["reason"] != "blob_conflict" {
		t.Fatalf("%d %v", code, resp)
	}
	if s, _ := resp["slugs"].([]any); len(s) != 2 {
		t.Fatalf("%v", resp)
	}
}

func TestToExternal_startNeedsConfirmAndValidJSON(t *testing.T) {
	e := newLocalEnv(t)
	for _, body := range []string{`{}`, `{"confirm":false}`} {
		if code, resp := e.post(t, toExtStart, body); code != http.StatusBadRequest || resp["code"] != "confirm_required" {
			t.Fatalf("%s: %d %v", body, code, resp)
		}
	}
	if code, _ := e.post(t, toExtStart, `{`); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", code)
	}
	if code, _ := e.post(t, toExtPlan, `{`); code != http.StatusBadRequest {
		t.Fatalf("bad JSON plan: %d", code)
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("recorded")
	}
}

func TestToExternal_writesAreRefusedWhileItRunsAndAfterwardsUntilRestart(t *testing.T) {
	e := newLocalEnv(t)
	hold, reached := make(chan struct{}), make(chan struct{})
	var once sync.Once
	e.s3.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "index.md") {
			once.Do(func() { close(reached) })
			<-hold
		}
		return 0
	}
	t.Cleanup(func() { e.s3.Inject = nil })
	if code, resp := e.start(t); code != http.StatusAccepted {
		t.Fatalf("%d %v", code, resp)
	}
	t.Cleanup(e.idle)
	select {
	case <-reached:
	case <-time.After(10 * time.Second):
		t.Fatal("the copy never started")
	}
	rr := httpDo(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{}`, map[string]string{"Content-Type": "application/json"})
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrating) {
		t.Fatalf("during the run: %d %s", rr.Code, rr.Body)
	}
	if code, resp := e.start(t); code != http.StatusConflict || resp["code"] != "migration_exists" {
		t.Fatalf("a second start: %d %v", code, resp)
	}
	close(hold)
	e.wait(t, storecfg.MigrationComplete)
	rr = httpDo(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{}`, map[string]string{"Content-Type": "application/json"})
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrationDone) {
		t.Fatalf("after the run: %d %s", rr.Code, rr.Body)
	}
}

func TestToExternal_cancelDropsTheRecordAndKeepsTheModeUntouched(t *testing.T) {
	e := newLocalEnv(t)
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	e.wait(t, storecfg.MigrationComplete)
	if rr := httpDo(t, e.srv, http.MethodDelete, changePath, "", nil); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if _, ok, _ := storecfg.ReadPending(e.srv.cfg.DataDir); ok {
		t.Fatal("pending kept")
	}
	if _, ok, _ := storecfg.ReadMode(e.srv.cfg.DataDir); ok {
		t.Fatal("a cancelled move wrote the mode")
	}
}

// --- faults ---

func TestToExternal_aKilledRunResumesAtStartWithoutCopyingAgain(t *testing.T) {
	e := newLocalEnv(t)
	var mu sync.Mutex
	puts := map[string]int{}
	e.s3.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			mu.Lock()
			puts[r.URL.Path]++
			mu.Unlock()
		}
		return 0
	}
	killed := make(chan struct{})
	e.srv.migr.hook = func(n int64) error {
		if n == 2 {
			close(killed)
			return context.Canceled // the process dies after the second object
		}
		return nil
	}
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	select {
	case <-killed:
	case <-time.After(10 * time.Second):
		t.Fatal("the run never reached the second object")
	}
	e.srv.stopMigration()
	if m := e.record(t); m.State != storecfg.MigrationRunning || m.Verified != 2 || m.Kind != storecfg.KindToExternal {
		t.Fatalf("record %+v", m)
	}
	e.srv.migr.hook = nil
	e.srv.initMigration() // the next start
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if m.Verified != 6 {
		t.Fatalf("%+v", m)
	}
	mu.Lock()
	defer mu.Unlock()
	for path, n := range puts {
		if n != 1 {
			t.Errorf("%s written %d times", path, n)
		}
	}
	e.object(t, m.DstID+"/work/trash/old.md")
}

func TestToExternal_aFailingDestinationStopsTheRunAndStartResumesIt(t *testing.T) {
	e := newLocalEnv(t)
	e.s3.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, ".md") && strings.Contains(r.URL.Path, "sub%20dir/") {
			return 500
		}
		return 0
	}
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	if m := e.wait(t, storecfg.MigrationFailed); m.Reason != "unavailable" {
		t.Fatalf("%+v", m)
	}
	if _, ok, _ := storecfg.ReadPending(e.srv.cfg.DataDir); ok {
		t.Fatal("a failed run queued the switch")
	}
	rr := httpDo(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{}`, map[string]string{"Content-Type": "application/json"})
	if rr.Code != http.StatusLocked || !strings.Contains(rr.Body.String(), codeMigrationFailed) {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	e.s3.Inject = nil
	code, resp := e.start(t)
	if code != http.StatusAccepted || resp["resumed"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	m := e.wait(t, storecfg.MigrationComplete)
	if got := e.object(t, m.DstID+"/work/vault/sub%20dir/my%20note%20%C3%A9.md"); got != "# b" {
		t.Fatalf("%q", got)
	}
}

func TestToExternal_aSourceFileRemovedMidCopyFailsTheRunAndTheResumeSkipsIt(t *testing.T) {
	e := newLocalEnv(t)
	gone := filepath.Join(e.nb.Layout.Vault(), "sub dir", "my note é.md")
	e.srv.migr.hook = func(n int64) error {
		if n == 1 {
			return os.Remove(gone)
		}
		return nil
	}
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationFailed)
	e.srv.migr.hook = nil
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	m := e.wait(t, storecfg.MigrationComplete)
	if _, ok := e.s3.Object(m.DstID + "/work/vault/sub%20dir/my%20note%20%C3%A9.md"); ok {
		t.Fatal("a removed note was copied")
	}
	e.object(t, m.DstID+"/work/vault/index.md")
	e.object(t, m.DstID+"/work/trash/old.md")
}

func TestToExternal_aFileChangedAfterItWasCopiedIsCarriedOverBeforeTheSwitch(t *testing.T) {
	e := newLocalEnv(t)
	edit := filepath.Join(e.nb.Layout.Vault(), "index.md")
	e.srv.migr.hook = func(n int64) error {
		if n == 1 {
			return os.WriteFile(edit, []byte("# edited while copying"), 0o644)
		}
		return nil
	}
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	m := e.wait(t, storecfg.MigrationComplete)
	if got := e.object(t, m.DstID+"/work/vault/index.md"); got != "# edited while copying" {
		t.Fatalf("%q", got)
	}
}

func TestToExternal_aRecordOfAnUnknownDirectionFailsInsteadOfGuessing(t *testing.T) {
	e := newLocalEnv(t)
	// a kind the record validation would refuse to write: only a launch can meet it
	m := storecfg.Migration{Kind: "sideways", Dest: e.srv.currentTestLocation(), SrcID: oldStoreID, DstID: newStoreID, State: storecfg.MigrationRunning}
	if err := e.srv.launchMigration(m); err == nil {
		t.Fatal("no error")
	}
	if got, _ := e.srv.migrationSnapshot(); got.State != storecfg.MigrationFailed || got.Reason != "unsupported" {
		t.Fatalf("%+v", got)
	}
}

// --- ask, decline, fresh install ---

func (e *localEnv) ask(t *testing.T) map[string]any {
	t.Helper()
	code, resp := e.get(t, modePath)
	if code != http.StatusOK {
		t.Fatalf("%d %v", code, resp)
	}
	return resp
}

func TestStorageMode_reportsTheStateAndNeverASecret(t *testing.T) {
	e := newLocalEnv(t)
	resp := e.ask(t)
	if resp["effective"] != "local" || resp["s3Configured"] != true || resp["ask"] != true || resp["declined"] != false || resp["mode"] != "" {
		t.Fatalf("%v", resp)
	}
	raw, _ := json.Marshal(resp)
	if strings.Contains(string(raw), e.s3.URL) || strings.Contains(string(raw), offsiteSecret) {
		t.Fatal("the answer names the endpoint or a secret")
	}
	e.srv.cfg.S3Notes = true
	if resp := e.ask(t); resp["effective"] != "external" || resp["ask"] != false {
		t.Fatalf("%v", resp)
	}
}

func TestStorageMode_askMatrix(t *testing.T) {
	cases := map[string]struct {
		prep func(e *localEnv)
		ask  bool
	}{
		"offered":        {func(e *localEnv) {}, true},
		"not configured": {func(e *localEnv) { e.srv.cfg.S3Endpoint = "" }, false},
		"mode external":  {func(e *localEnv) { mustWriteMode(t, e, storecfg.Mode{Mode: storecfg.ModeExternal}) }, false},
		"mode local":     {func(e *localEnv) { mustWriteMode(t, e, storecfg.Mode{Mode: storecfg.ModeLocal}) }, false},
		"declined":       {func(e *localEnv) { mustWriteMode(t, e, storecfg.Mode{DeclinedAt: time.Now()}) }, false},
		"env opt-in":     {func(e *localEnv) { e.srv.cfg.S3Notes = true }, false},
		"migration":      {func(e *localEnv) { e.srv.migr.active.Store(true) }, false},
		"pending":        {func(e *localEnv) { mustPending(t, e) }, false},
		"nothing local":  {func(e *localEnv) { emptyNotebook(t, e) }, false},
		"another store": {func(e *localEnv) {
			putChangeObj(t, e.s3, objstore.MarkerKey, `{"store_id":"`+newStoreID+`","format_version":1}`)
		}, false},
		"unknown data":      {func(e *localEnv) { putChangeObj(t, e.s3, "stray", "x") }, false},
		"store unreachable": {func(e *localEnv) { e.s3.Inject = func(*http.Request) int { return 503 } }, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLocalEnv(t)
			c.prep(e)
			if got := e.ask(t)["ask"]; got != c.ask {
				t.Fatalf("ask = %v, want %v", got, c.ask)
			}
		})
	}
}

func TestStorageMode_aRecordedRunMeansNoAskAndIsShown(t *testing.T) {
	e := newLocalEnv(t)
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
	resp := e.ask(t)
	if resp["ask"] != false || resp["migration"] == nil {
		t.Fatalf("%v", resp)
	}
}

func TestStorageMode_aLocalOnlyTrashOrAttachmentCountsAsLocalData(t *testing.T) {
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	if e.ask(t)["ask"] != false {
		t.Fatal("an empty notebook must not ask")
	}
	if err := os.MkdirAll(e.nb.Layout.Trash(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.nb.Layout.Trash(), "old.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	e.srv.askCache.drop() // the answer above is cached for a few seconds
	if e.ask(t)["ask"] != true {
		t.Fatal("a trashed note is local data")
	}
}

func TestStorageMode_aBrokenModeFileIsAnError(t *testing.T) {
	e := newLocalEnv(t)
	if err := os.WriteFile(filepath.Join(e.srv.cfg.DataDir, storecfg.ModeFile), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.get(t, modePath); code != http.StatusInternalServerError {
		t.Fatalf("%d", code)
	}
	if code, _ := e.post(t, toExtDecline, `{}`); code != http.StatusInternalServerError {
		t.Fatalf("decline: %d", code)
	}
}

// notebook ids in the real format (frontmatter.NewID)
const (
	bkA = "0000000000000000000000000AAA"
	bkB = "0000000000000000000000000BBB"
	bkC = "0000000000000000000000000CCC"
)

func TestToExternal_declinePersistsTheAnswerKeepingTheOtherFields(t *testing.T) {
	e := newLocalEnv(t)
	mustWriteMode(t, e, storecfg.Mode{Books: map[string]string{bkA: storecfg.ModeLocal}, CleanupOffer: &storecfg.CleanupOffer{At: time.Unix(5, 0)}})
	code, resp := e.post(t, toExtDecline, `{}`)
	if code != http.StatusOK || resp["declined"] != true {
		t.Fatalf("%d %v", code, resp)
	}
	m, ok, err := storecfg.ReadMode(e.srv.cfg.DataDir)
	if err != nil || !ok || m.DeclinedAt.IsZero() || m.Books[bkA] != storecfg.ModeLocal || m.CleanupOffer == nil || m.Mode != "" {
		t.Fatalf("%+v %v %v", m, ok, err)
	}
	first := m.DeclinedAt
	if code, _ := e.post(t, toExtDecline, `{}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if m, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir); !m.DeclinedAt.Equal(first) {
		t.Fatal("a second decline moved the time")
	}
	if resp := e.ask(t); resp["ask"] != false || resp["declined"] != true {
		t.Fatalf("%v", resp)
	}
	// the owner can still move later; starting clears the answer
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	e.wait(t, storecfg.MigrationComplete)
	if m, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir); !m.DeclinedAt.IsZero() || m.Books[bkA] != storecfg.ModeLocal {
		t.Fatalf("%+v", m)
	}
}

func mustWriteMode(t *testing.T, e *localEnv, m storecfg.Mode) {
	t.Helper()
	if err := storecfg.WriteMode(e.srv.cfg.DataDir, m); err != nil {
		t.Fatal(err)
	}
}

func mustPending(t *testing.T, e *localEnv) {
	t.Helper()
	if err := storecfg.WritePending(e.srv.cfg.DataDir, storecfg.Pending{Location: e.srv.currentTestLocation(), StoreID: newStoreID, Choice: storecfg.ChoiceStartFresh}); err != nil {
		t.Fatal(err)
	}
}

// emptyNotebook leaves the notebook with no note, trash entry or attachment.
func emptyNotebook(t *testing.T, e *localEnv) {
	t.Helper()
	for _, d := range []string{e.nb.Layout.Vault(), e.nb.Layout.Trash(), e.nb.Layout.Resources()} {
		ents, _ := os.ReadDir(d)
		for _, en := range ents {
			if en.Name() != ".git" {
				if err := os.RemoveAll(filepath.Join(d, en.Name())); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestInitStorageMode_aFreshInstallGoesStraightToTheObjectStore(t *testing.T) {
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	e.srv.initStorageMode()
	if !e.srv.noteRemoteEnabled() {
		t.Fatal("notes are not external")
	}
	if m, ok, _ := storecfg.ReadMode(e.srv.cfg.DataDir); !ok || m.Mode != storecfg.ModeExternal {
		t.Fatalf("%+v %v", m, ok)
	}
	if resp := e.ask(t); resp["effective"] != "external" || resp["ask"] != false {
		t.Fatalf("%v", resp)
	}
	if !strings.Contains(e.logs.String(), "fresh install") {
		t.Fatal("not logged")
	}
}

func TestInitStorageMode_aFreshServerWithItsOwnStoreInTheLocationAlsoGoesExternal(t *testing.T) {
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	if err := objstore.FileIdentity(filepath.Join(e.srv.cfg.DataDir, storecfg.StoreIDFile)).Save(oldStoreID); err != nil {
		t.Fatal(err)
	}
	putChangeObj(t, e.s3, objstore.MarkerKey, `{"store_id":"`+oldStoreID+`","format_version":1}`)
	e.srv.initStorageMode()
	if !e.srv.noteRemoteEnabled() {
		t.Fatal("notes are not external")
	}
}

func TestInitStorageMode_staysLocalWheneverAnythingSpeaksAgainstIt(t *testing.T) {
	cases := map[string]func(e *localEnv){
		"notes here":     func(e *localEnv) {},
		"not configured": func(e *localEnv) { emptyNotebook(t, e); e.srv.cfg.S3Endpoint = "" },
		"declined":       func(e *localEnv) { emptyNotebook(t, e); mustWriteMode(t, e, storecfg.Mode{DeclinedAt: time.Now()}) },
		"mode local":     func(e *localEnv) { emptyNotebook(t, e); mustWriteMode(t, e, storecfg.Mode{Mode: storecfg.ModeLocal}) },
		"another store": func(e *localEnv) {
			emptyNotebook(t, e)
			putChangeObj(t, e.s3, objstore.MarkerKey, `{"store_id":"`+newStoreID+`","format_version":1}`)
		},
		"unreachable": func(e *localEnv) { emptyNotebook(t, e); e.s3.Inject = func(*http.Request) int { return 503 } },
		"pending":     func(e *localEnv) { emptyNotebook(t, e); mustPending(t, e) },
		"broken mode": func(e *localEnv) {
			emptyNotebook(t, e)
			_ = os.WriteFile(filepath.Join(e.srv.cfg.DataDir, storecfg.ModeFile), []byte("{"), 0o600)
		},
	}
	for name, prep := range cases {
		t.Run(name, func(t *testing.T) {
			e := newLocalEnv(t)
			prep(e)
			before, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir)
			e.srv.initStorageMode()
			if e.srv.noteRemoteEnabled() {
				t.Fatal("notes went external")
			}
			if after, _, _ := storecfg.ReadMode(e.srv.cfg.DataDir); after.Mode != before.Mode {
				t.Fatalf("the mode file changed: %+v", after)
			}
		})
	}
}

func TestInitStorageMode_theFlagIsSafeToReadWhileItIsSet(t *testing.T) {
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				_ = e.srv.noteRemoteEnabled()
			}
		}()
	}
	e.srv.initStorageMode()
	wg.Wait()
}

func TestInitStorageMode_aWriteFailureLeavesNotesLocal(t *testing.T) {
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	if err := os.Chmod(e.srv.cfg.DataDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(e.srv.cfg.DataDir, 0o755) })
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	e.srv.initStorageMode()
	if e.srv.noteRemoteEnabled() {
		t.Fatal("notes went external although the choice could not be saved")
	}
}

func TestToExternal_routesRefuseAFormPostAndBadJSON(t *testing.T) {
	e := newLocalEnv(t)
	for _, path := range []string{toExtPlan, toExtStart, toExtDecline} {
		rr := httpDo(t, e.srv, http.MethodPost, path, "confirm=true", map[string]string{"Content-Type": "application/x-www-form-urlencoded"})
		if rr.Code < 400 || rr.Code >= 500 {
			t.Fatalf("%s as a form: %d", path, rr.Code)
		}
	}
	for _, path := range []string{toExtPlan, toExtStart} {
		if code, _ := e.post(t, path, `{"confirm":`); code != http.StatusBadRequest {
			t.Fatalf("%s with broken JSON: %d", path, code)
		}
	}
	if _, ok, _ := storecfg.ReadMigration(e.srv.cfg.DataDir); ok {
		t.Fatal("a refused request recorded a migration")
	}
	if _, ok, _ := storecfg.ReadMode(e.srv.cfg.DataDir); ok {
		t.Fatal("a refused request wrote the mode")
	}
}

// --- fail closed and cache (SEC-1.1, SEC-1.2) ---

func TestLocalHasNotes_anUnreadableVaultCountsAsHavingNotes(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads anything")
	}
	e := newLocalEnv(t)
	emptyNotebook(t, e)
	if localHasNotes(e.nb) {
		t.Fatal("an empty vault has no notes")
	}
	v := e.nb.Layout.Vault()
	if err := os.Chmod(v, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(v, 0o755) })
	if !localHasNotes(e.nb) {
		t.Fatal("an unreadable vault must count as having notes")
	}
	e.srv.initStorageMode()
	if e.srv.noteRemoteEnabled() {
		t.Fatal("the fresh-install rule must fail closed")
	}
}

func TestLocalHasNotes_aMissingVaultHasNoNotes(t *testing.T) {
	e := newLocalEnv(t)
	if err := os.RemoveAll(e.nb.Layout.Vault()); err != nil {
		t.Fatal(err)
	}
	if localHasNotes(e.nb) {
		t.Fatal("a vault that does not exist has no notes")
	}
}

// askClock gives the server a clock the test moves.
type askClock struct{ t time.Time }

func (c *askClock) now() time.Time { return c.t }

func newClockedEnv(t *testing.T) (*localEnv, *askClock) {
	t.Helper()
	e := newLocalEnv(t)
	c := &askClock{t: time.Unix(1_000_000, 0)}
	e.srv.askCache.now = c.now
	return e, c
}

func TestStorageMode_theExpensiveChecksAreCachedFor15Seconds(t *testing.T) {
	e, clock := newClockedEnv(t)
	if e.ask(t)["ask"] != true {
		t.Fatal("not offered")
	}
	emptyNotebook(t, e)
	if e.ask(t)["ask"] != true {
		t.Fatal("the answer must come from the cache within the window")
	}
	clock.t = clock.t.Add(askCacheTTL - time.Second)
	if e.ask(t)["ask"] != true {
		t.Fatal("still inside the window")
	}
	clock.t = clock.t.Add(2 * time.Second)
	if e.ask(t)["ask"] != false {
		t.Fatal("the window passed: the disks are read again")
	}
}

func TestStorageMode_aCachedAnswerSkipsTheStore(t *testing.T) {
	e, clock := newClockedEnv(t)
	e.ask(t)
	hits := 0
	e.s3.Inject = func(*http.Request) int { hits++; return 0 }
	e.ask(t)
	if hits != 0 {
		t.Fatalf("%d store requests for a cached answer", hits)
	}
	clock.t = clock.t.Add(askCacheTTL + time.Second)
	e.ask(t)
	if hits == 0 {
		t.Fatal("an expired answer must ask the store")
	}
}

func TestStorageMode_declineAndStartAndCleanupDropTheCache(t *testing.T) {
	e, _ := newClockedEnv(t)
	e.ask(t)
	if e.srv.askCache.val == nil {
		t.Fatal("nothing cached")
	}
	if code, _ := e.post(t, toExtDecline, `{}`); code != http.StatusOK {
		t.Fatal(code)
	}
	if e.srv.askCache.val != nil {
		t.Fatal("decline kept the cache")
	}
	e.ask(t)
	if code, _ := e.start(t); code != http.StatusAccepted {
		t.Fatal(code)
	}
	t.Cleanup(e.idle)
	if e.srv.askCache.val != nil {
		t.Fatal("start kept the cache")
	}
	e.srv.askCache.set(true)
	e.srv.askCache.drop()
	if e.srv.askCache.val != nil {
		t.Fatal("drop kept the value")
	}
}
